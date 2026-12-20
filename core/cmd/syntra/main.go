// Syntra's Linux pilot CLI shares a private account connection with local tools.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/term"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/contentintegrity/actionable"
	"syntra.local/mcp/internal/toolclient"
	"syntra.local/mcp/internal/toolwatch"
)

var version = "0.0.0-handoff"

func main() {
	machinePresentation = machineCommand(os.Args[1:])
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e := run(ctx, os.Args[1:]); e != nil {
		var reason *actionable.Error
		if errors.As(e, &reason) || toolclient.IsConnectionDiagnostic(e) {
			fmt.Fprintln(os.Stderr, humanDiagnostic(e, os.Args[1:]))
		} else {
			fmt.Fprintln(os.Stderr, "syntra:", humanDiagnostic(e, os.Args[1:]))
		}
		if errors.Is(e, toolwatch.ErrAuthRevoked) {
			if os.Getenv("SYNTRA_WATCH_LAUNCHD") == "1" {
				// launchd cannot exclude exit codes under KeepAlive.SuccessfulExit=false;
				// exit 0 so macOS stops retry-looping with a revoked credential.
				os.Exit(0)
			}
			os.Exit(toolwatch.ExitAuthRevoked)
		}
		os.Exit(1)
	}
}

func run(parent context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: syntra login|relogin|logout|status|identity|disconnect|forget [options]")
	}
	command := args[0]
	if command == "--help" || command == "-h" || command == "help" && len(args) == 1 {
		printHelp("")
		return nil
	}
	if command == "help" && len(args) == 2 {
		if _, ok := helpEntries[args[1]]; !ok {
			return unknownCommand(args[1])
		}
		printHelp(args[1])
		return nil
	}
	if _, ok := helpEntries[command]; ok && len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		printHelp(command)
		return nil
	}
	if (command == "version" || command == "--version") && len(args) == 1 {
		fmt.Println(version)
		return nil
	}
	if command == "mcp" {
		return runMCP(parent, args[1:])
	}
	if command == "watch" {
		return runWatch(parent, args[1:])
	}
	if isContentCommand(command) {
		return runContent(parent, args)
	}
	// relogin is a browser login that renews the connection and offers every permission.
	relogin := command == "relogin"
	if relogin {
		command = "login"
	}
	if command != "login" && command != "status" && command != "identity" && command != "logout" && command != "disconnect" && command != "forget" {
		return unknownCommand(command)
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("profile-dir", "", "absolute private profile directory; existing parent required")
	api := flags.String("api", "", "exact HTTPS API origin")
	method := flags.String("method", "browser", "login method: browser (default) or otp")
	browserOrigin := flags.String("browser-origin", "", "exact HTTPS origin trusted for browser consent")
	noBrowser := flags.Bool("no-browser", false, "print the verification URL and code without opening a browser")
	reauthorize := flags.Bool("reauthorize", false, "deliberately replace a compatible active connection through browser consent")
	label := flags.String("label", "Syntra local tools", "connection label (login)")
	lifetime := flags.Int("lifetime-seconds", 2592000, "absolute lifetime 300..7776000 (login)")
	prepare := flags.Bool("prepare", false, "enable attachment uploads (login)")
	publish := flags.Bool("publish", false, "enable publication, requires --prepare (login)")
	workQueue := flags.Bool("work-queue", false, "request access to the account's personal work queue (login)")
	publishMilestone := flags.Bool("publish-milestone", false, "request milestone publication with explicit browser consent (login)")
	markRead := flags.Bool("mark-read", false, "removed: agents never mark threads read")
	timeout := flags.Duration("timeout", 5*time.Minute, "operation/lock deadline")
	if err := flags.Parse(args[1:]); err != nil {
		return optionError(command, err)
	}
	if flags.NArg() != 0 {
		return optionError(command, nil)
	}
	if *markRead {
		return errors.New("--mark-read was removed: agents never mark threads read; a thread is read when a person opens it in the Syntra web app")
	}
	if *timeout <= 0 || *timeout > 10*time.Minute {
		return fmt.Errorf("--timeout must be positive and at most 10m. %s", usage(command))
	}
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	if command != "login" {
		bad := ""
		flags.Visit(func(f *flag.Flag) {
			if f.Name != "api" && f.Name != "profile-dir" && f.Name != "timeout" {
				bad = f.Name
			}
		})
		if bad != "" {
			return fmt.Errorf("login option --%s is unavailable for this command. %s", bad, usage(command))
		}
	}
	if *dir == "" {
		resolved, err := toolclient.DefaultProfileDir()
		if err != nil {
			return err
		}
		*dir = resolved
	}
	if command == "login" {
		if *method != "browser" && *method != "otp" {
			return errors.New("login method must be browser or otp")
		}
		if relogin && *method != "browser" {
			return errors.New("relogin uses browser consent; for OTP use login")
		}
		if *method == "browser" {
			return runBrowserLoginCommand(ctx, *dir, *api, *browserOrigin, *label, *lifetime, requestedCapabilities(*prepare, *publish, *workQueue, *publishMilestone), *noBrowser, *reauthorize, relogin, flags)
		}
		if flagWasSet(flags, "publish-milestone") {
			return errors.New("--publish-milestone requires browser consent")
		}
		if *noBrowser || *reauthorize || flagWasSet(flags, "browser-origin") {
			return errors.New("--no-browser, --reauthorize and --browser-origin are available only with browser login")
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) {
			return errors.New("OTP login requires a human terminal on stdin and stderr; use the human CLI outside MCP")
		}
	}
	store, e := toolclient.OpenStore(ctx, *dir)
	if e != nil {
		if command == "status" && errors.Is(e, os.ErrNotExist) {
			printProfileStatus(ctx, os.Stderr, *dir, nil)
		}
		if command == "logout" && errors.Is(e, os.ErrNotExist) {
			printLoggedOut(os.Stdout)
			return nil
		}
		if command != "login" && command != "forget" {
			return toolclient.ProfileError(*dir, e)
		}
		return e
	}
	defer store.Close()
	if command == "login" {
		if *lifetime < 300 || *lifetime > 7776000 {
			return toolclient.ErrProfile
		}
		if *api == "" {
			*api = toolclient.DefaultBrowserAPIOrigin
		}
		caps := requestedCapabilities(*prepare, *publish, *workQueue, false)
		config := toolclient.Config{APIOrigin: *api, Label: *label, Capabilities: caps, LifetimeSeconds: int32(*lifetime)}
		if config.Validate() != nil {
			return errors.New("invalid login configuration or capability selection")
		}
		client, e := toolclient.NewClient(*api, nil)
		if e != nil {
			return e
		}
		attempt, e := client.PrepareOTP(store, config)
		if e != nil {
			return e
		}
		email, e := readHuman(ctx, terminalText("Email: ", "Correo electrónico: "))
		if e != nil {
			return e
		}
		defer clear(email)
		if e = client.RequestOTP(ctx, attempt, string(email)); e != nil {
			return e
		}
		code, e := readHuman(ctx, terminalText("Email OTP (hidden): ", "Código OTP del correo (oculto): "))
		if e != nil {
			return e
		}
		defer clear(code)
		proof, e := client.VerifyOTP(ctx, attempt, string(email), code)
		clear(code)
		if e != nil {
			return e
		}
		profile, e := client.CompleteLogin(ctx, store, attempt, proof)
		proof.Proof = ""
		if e != nil {
			return e
		}
		printLoginSuccess(os.Stdout, profile)
		return nil
	}
	if command == "forget" {
		if e = store.Remove(); errors.Is(e, os.ErrNotExist) {
			return errors.New("no local profile or pending browser attempt")
		}
		if e != nil {
			return e
		}
		fmt.Fprintln(os.Stdout, terminalText("Local profile and pending browser attempt removed. This does not revoke any server connection.", "Se eliminaron el perfil local y el intento pendiente en el navegador. Esto no revoca ninguna conexión del servidor."))
		return nil
	}
	p, e := store.Load()
	if command == "logout" && (errors.Is(e, os.ErrNotExist) || e == nil && p.State != "active") {
		// Nothing active to revoke: clear any unfinished attempt too.
		if e = store.Remove(); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		printLoggedOut(os.Stdout)
		return nil
	}
	if e != nil {
		if command == "status" && errors.Is(e, os.ErrNotExist) {
			printProfileStatus(ctx, os.Stderr, *dir, nil)
		}
		return toolclient.ProfileError(*dir, e)
	}
	if *api != "" && *api != p.Config.APIOrigin {
		return errors.New("API override does not match retained profile origin")
	}
	if command == "status" {
		printProfileStatus(ctx, os.Stdout, *dir, p)
		return nil
	}
	if p.State != "active" {
		return errors.New("unresolved issuance; repeat the exact human login to recover")
	}
	client, e := toolclient.NewClient(p.Config.APIOrigin, nil)
	if e != nil {
		return e
	}
	switch command {
	case "identity":
		q, e := client.Identity(ctx, p)
		if e != nil {
			return toolclient.ConnectionError(*dir, p, e)
		}
		fmt.Fprintf(os.Stdout, terminalText("Account %s; connection %s; expires %s.\n", "Cuenta %s; conexión %s; vence %s.\n"), q.OwnerUserId, q.Id, p.ExpiresAt)
	case "logout":
		// An expired or already revoked connection still logs out locally.
		if e = client.Disconnect(ctx, p); e != nil && connect.CodeOf(e) != connect.CodeUnauthenticated {
			return toolclient.ConnectionError(*dir, p, e)
		}
		if e = store.Remove(); e != nil {
			return e
		}
		printLoggedOut(os.Stdout)
	case "disconnect":
		if e = client.Disconnect(ctx, p); e != nil {
			return toolclient.ConnectionError(*dir, p, e)
		}
		if e = store.Remove(); e != nil {
			return e
		}
		fmt.Fprintln(os.Stdout, terminalText("Connection revoked; local profile removed.", "Conexión revocada; perfil local eliminado."))
	}
	return nil
}

func printLoggedOut(out io.Writer) {
	fmt.Fprintln(out, terminalText("Logged out. Run syntra relogin to connect again.", "Sesión cerrada. Ejecuta syntra relogin para volver a conectar."))
}

// printProfileStatus writes the profile diagnosis to out: stdout for a retained
// profile, stderr when there is none (a failing command keeps stdout empty).
func printLoginSuccess(out io.Writer, profile *toolclient.Profile) {
	fmt.Fprintf(out, terminalText("Connected account %s; connection %s; expires %s.\n", "Cuenta conectada %s; conexión %s; vence %s.\n"), profile.AccountID, profile.ConnectionID, profile.ExpiresAt)
	fmt.Fprintln(out, terminalText("To connect your agent, run syntra setup --agent codex (or claude-code or opencode), then restart the agent host.", "Para conectar tu agente, ejecuta syntra setup --agent codex (o claude-code u opencode) y reinicia el entorno del agente."))
	fmt.Fprintln(out, terminalText("Run syntra setup --help for options. If you built the native binary, setup is available in @synapsync/syntra-mcp.", "Ejecuta syntra setup --help para ver las opciones. Si compilaste el binario nativo, setup está disponible en @synapsync/syntra-mcp."))
}

func printProfileStatus(ctx context.Context, out io.Writer, dir string, p *toolclient.Profile) {
	status := toolclient.DescribeProfile(ctx, dir, p)
	if terminalLanguage() == toolclient.TerminalSpanish {
		kind := "personalizado"
		if status.DefaultSharedProfile {
			kind = "compartido predeterminado"
		}
		fmt.Fprintf(out, "Directorio del perfil: %q (%s)\n", status.ProfileDir, kind)
	} else {
		fmt.Fprintln(out, status.ProfileLine())
	}
	if p != nil {
		fmt.Fprintf(out, terminalText("Profile state: %s\nAccount: %s\nAPI origin: %s\nCapabilities: %s\n", "Estado del perfil: %s\nCuenta: %s\nOrigen de API: %s\nPermisos: %s\n"),
			p.State, p.AccountID, status.APIOrigin, strings.Join(status.CapabilityNames, ", "))
		if status.DaysLeft != nil {
			unit := terminalText("days", "días")
			if *status.DaysLeft == 1 {
				unit = terminalText("day", "día")
			}
			fmt.Fprintf(out, terminalText("Connection: %q (%s)\nExpires: %s (%d %s left)\n", "Conexión: %q (%s)\nVence: %s (quedan %d %s)\n"),
				p.Config.Label, status.ShortConnectionID, p.ExpiresAt, *status.DaysLeft, unit)
		}
	}
	if status.ProfileWarning != "" {
		warning := status.ProfileWarning
		if terminalLanguage() == toolclient.TerminalSpanish {
			warning = strings.Replace(warning, "Another profile exists at ", "Existe otro perfil en ", 1)
			warning = strings.Replace(warning, "agents using different profile dirs do not share logins.", "los agentes que usan directorios de perfil distintos no comparten sesiones.", 1)
			warning = strings.Replace(warning, "Agents using different profile dirs do not share logins.", "Los agentes que usan directorios de perfil distintos no comparten sesiones.", 1)
		}
		fmt.Fprintln(out, warning)
	}
}

func flagWasSet(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func runBrowserLoginCommand(ctx context.Context, profileDir, apiOrigin, browserOrigin, label string, lifetime int, requested []v1.ToolCapability, noBrowser, reauthorize, relogin bool, flags *flag.FlagSet) error {
	store, err := toolclient.OpenStore(ctx, profileDir)
	if err != nil {
		return err
	}
	previous, _, pending, err := store.BrowserSnapshot(ctx)
	if err != nil {
		store.Close()
		return err
	}
	if err = store.Close(); err != nil {
		return err
	}

	apiWasSet := flagWasSet(flags, "api")
	browserOriginWasSet := flagWasSet(flags, "browser-origin")
	labelWasSet := flagWasSet(flags, "label")
	lifetimeWasSet := flagWasSet(flags, "lifetime-seconds")
	capabilityFlagsSet := flagWasSet(flags, "prepare") || flagWasSet(flags, "publish") || flagWasSet(flags, "work-queue") || flagWasSet(flags, "publish-milestone")
	if relogin {
		reauthorize = true
		// An unfinished browser attempt keeps its own permissions and is resumed.
		if pending == nil && !capabilityFlagsSet {
			requested, capabilityFlagsSet = requestedCapabilities(true, true, true, true), true
		}
	}
	explicitConfig := apiWasSet || browserOriginWasSet || labelWasSet || lifetimeWasSet || capabilityFlagsSet
	if (apiWasSet && apiOrigin == "") || (browserOriginWasSet && browserOrigin == "") || (labelWasSet && label == "") || (lifetimeWasSet && lifetime == 0) {
		return errors.New("explicit browser configuration values cannot be empty or zero")
	}

	if pending != nil {
		if !apiWasSet {
			apiOrigin = pending.Config.APIOrigin
		}
		if !browserOriginWasSet {
			browserOrigin = pending.Config.BrowserOrigin
		}
		if !labelWasSet {
			label = pending.Config.Label
		}
		if !lifetimeWasSet {
			lifetime = int(pending.Config.LifetimeSeconds)
		}
	} else if previous != nil {
		if !apiWasSet {
			apiOrigin = previous.Config.APIOrigin
		}
		if !browserOriginWasSet && previous.Version == 2 {
			browserOrigin = previous.BrowserOrigin
		}
		if !labelWasSet {
			label = previous.Config.Label
		}
		if !lifetimeWasSet {
			lifetime = int(previous.Config.LifetimeSeconds)
		}
	}
	if previous != nil && pending == nil && !reauthorize {
		capabilities := previous.Config.Capabilities
		if capabilityFlagsSet {
			capabilities = requested
		}
		if !toolclient.BrowserConfigMatchesProfile(previous, toolclient.BrowserConfig{
			APIOrigin: apiOrigin, BrowserOrigin: browserOrigin, Label: label,
			Capabilities:    capabilities,
			LifetimeSeconds: int32(lifetime),
		}) {
			if explicitConfig {
				return errors.New("requested browser configuration differs from the active connection; run syntra relogin to change permissions")
			}
			return errors.New("could not resolve the installed profile's browser configuration")
		}
		client, clientErr := toolclient.NewClient(previous.Config.APIOrigin, nil)
		if clientErr != nil {
			return clientErr
		}
		if _, clientErr = client.Identity(ctx, previous); clientErr != nil {
			return toolclient.ConnectionError(profileDir, previous, clientErr)
		}
		printLoginSuccess(os.Stdout, previous)
		return nil
	}

	if apiOrigin == "" {
		switch {
		case pending != nil:
			apiOrigin = pending.Config.APIOrigin
		case previous != nil:
			apiOrigin = previous.Config.APIOrigin
		default:
			apiOrigin = toolclient.DefaultBrowserAPIOrigin
		}
	}
	if browserOrigin == "" {
		switch {
		case pending != nil:
			browserOrigin = pending.Config.BrowserOrigin
		case previous != nil && previous.Version == 2:
			browserOrigin = previous.BrowserOrigin
		case apiOrigin == toolclient.DefaultBrowserAPIOrigin:
			browserOrigin = toolclient.DefaultBrowserVerificationOrigin
		default:
			return errors.New("a self-hosted API requires an explicit --browser-origin trust")
		}
	}
	if apiOrigin != toolclient.DefaultBrowserAPIOrigin && !browserOriginWasSet && pending == nil && (previous == nil || previous.Version != 2) {
		return errors.New("a self-hosted API requires an explicit --browser-origin trust")
	}
	if label == "" {
		switch {
		case pending != nil:
			label = pending.Config.Label
		case previous != nil:
			label = previous.Config.Label
		default:
			label = "Syntra local tools"
		}
	}
	if lifetime == 0 {
		switch {
		case pending != nil:
			lifetime = int(pending.Config.LifetimeSeconds)
		case previous != nil:
			lifetime = int(previous.Config.LifetimeSeconds)
		default:
			lifetime = 2592000
		}
	}
	if lifetime < 300 || lifetime > 7776000 {
		return toolclient.ErrProfile
	}
	var capabilities []v1.ToolCapability
	switch {
	case capabilityFlagsSet:
		capabilities = requested
	case pending != nil:
		capabilities = append([]v1.ToolCapability(nil), pending.Config.Capabilities...)
	case previous != nil:
		capabilities = append([]v1.ToolCapability(nil), previous.Config.Capabilities...)
	default:
		capabilities = []v1.ToolCapability{
			v1.ToolCapability_TOOL_CAPABILITY_READ,
			v1.ToolCapability_TOOL_CAPABILITY_PREPARE,
			v1.ToolCapability_TOOL_CAPABILITY_PUBLISH,
		}
	}
	config := toolclient.BrowserConfig{
		APIOrigin: apiOrigin, BrowserOrigin: browserOrigin, Label: label,
		Capabilities: capabilities, LifetimeSeconds: int32(lifetime),
	}
	if config.Validate() != nil {
		return errors.New("invalid browser login configuration or capability selection")
	}
	if previous != nil && pending == nil {
		if config.APIOrigin != previous.Config.APIOrigin || (previous.Version == 2 && config.BrowserOrigin != previous.BrowserOrigin) || config.LifetimeSeconds > previous.Config.LifetimeSeconds {
			return errors.New("reauthorization cannot change origin or extend the active lifetime")
		}
	}
	client, err := toolclient.NewClient(config.APIOrigin, nil)
	if err != nil {
		return err
	}
	profile, err := client.RunBrowserLogin(ctx, profileDir, config, toolclient.BrowserLoginOptions{
		NoBrowser: noBrowser, Reauthorize: reauthorize, Output: os.Stdout, Language: terminalLanguage(),
		OpenURL: openVerificationPage,
	})
	if err != nil {
		return err
	}
	printLoginSuccess(os.Stdout, profile)
	return nil
}

func requestedCapabilities(prepare, publish, workQueue, publishMilestone bool) []v1.ToolCapability {
	caps := []v1.ToolCapability{v1.ToolCapability_TOOL_CAPABILITY_READ}
	if prepare {
		caps = append(caps, v1.ToolCapability_TOOL_CAPABILITY_PREPARE)
	}
	if publish {
		caps = append(caps, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH)
	}
	if workQueue {
		caps = append(caps, v1.ToolCapability_TOOL_CAPABILITY_WORK_QUEUE)
	}
	if publishMilestone {
		caps = append(caps, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH_MILESTONE)
	}
	return caps
}

// MakeRaw and Terminal.ReadPassword are official terminal implementations.
// Disabling echo synchronously before the prompt prevents fast-input echo races.
// Restore the captured
// state on cancellation/SIGINT/SIGTERM as well as ordinary return. SIGKILL cannot
// execute cleanup. No stdin pipe, OTP flag, env lookup or model OTP prompt exists.
func readHuman(ctx context.Context, prompt string) ([]byte, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, errors.New("human terminal required")
	}
	state, e := term.MakeRaw(fd)
	if e != nil {
		return nil, errors.New("terminal unavailable")
	}
	defer term.Restore(fd, state)
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{io.LimitReader(os.Stdin, 255), os.Stderr}, "")
	type result struct {
		value []byte
		err   error
	}
	done := make(chan result, 1)
	go func() { line, e := terminal.ReadPassword(prompt); done <- result{[]byte(line), e} }()
	select {
	case <-ctx.Done():
		term.Restore(fd, state)
		fmt.Fprint(os.Stderr, "\r\n")
		return nil, errors.New("login cancelled or deadline exceeded")
	case r := <-done:
		fmt.Fprintln(os.Stderr)
		if r.err != nil {
			clear(r.value)
			return nil, errors.New("terminal input failed")
		}
		if len(r.value) > 254 {
			clear(r.value)
			return nil, errors.New("terminal input too long")
		}
		return r.value, nil
	}
}
