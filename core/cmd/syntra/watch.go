package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
	"syntra.local/mcp/internal/toolwatch"
)

func runWatch(ctx context.Context, args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "start":
			return runWatchStart(ctx, args[1:])
		case "stop":
			return runWatchStop(ctx, args[1:])
		case "restart":
			return runWatchRestart(ctx, args[1:])
		case "run":
			return runWatchDaemon(ctx, args[1:])
		case "pending":
			return runWatchPending(ctx, args[1:])
		case "inbox":
			return runWatchInbox(ctx, args[1:])
		case "status":
			return runWatchStatus(ctx, args[1:])
		case "ack":
			return runWatchAck(ctx, args[1:])
		case "snooze":
			return runWatchSnooze(ctx, args[1:])
		case "mute":
			return runWatchMute(ctx, args[1:])
		case "unwatch":
			return runWatchUnwatch(ctx, args[1:])
		case "hooks":
			return runWatchHooks(args[1:])
		default:
			return fmt.Errorf("unknown watch subcommand %q (expected: start, stop, restart, run, status, pending, inbox, ack, snooze, mute, unwatch, hooks)", args[0])
		}
	}
	return runWatchDaemon(ctx, args)
}

func resolveWatchProfileDir(dir string) (string, error) {
	raw := strings.TrimSpace(dir)
	if raw == "" {
		var err error
		raw, err = toolclient.DefaultProfileDir()
		if err != nil {
			return "", err
		}
	}
	return toolwatch.CanonicalProfileDir(raw)
}

func listAccessibleWorkspaceIDs(ctx context.Context, client *toolclient.Client, token, accountID string) ([]string, error) {
	var ids []string
	pageToken := ""
	for {
		req := connect.NewRequest(&v1.ListAccessibleWorkspacesRequest{PageSize: 100, PageToken: pageToken})
		req.Header().Set("Authorization", "Bearer "+token)
		res, err := client.Tools().ListAccessibleWorkspaces(ctx, req)
		if err != nil {
			return nil, err
		}
		for _, w := range res.Msg.Workspaces {
			if w != nil && w.MemberUserId == accountID && w.WorkspaceId != "" {
				ids = append(ids, w.WorkspaceId)
			}
		}
		if res.Msg.NextPageToken == "" {
			break
		}
		pageToken = res.Msg.NextPageToken
	}
	return ids, nil
}

func runWatchDaemon(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	api := fs.String("api", "", "exact HTTPS API origin")
	watchedOnly := fs.Bool("watched-only", false, "only notify on watched threads (ignore unwatched @mentions)")
	once := fs.Bool("once", false, "perform one resync pass and exit")
	noOSNotify := fs.Bool("no-os-notify", false, "disable desktop OS notifications")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	if fs.NArg() != 0 {
		return optionError("watch", nil)
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}

	// Acquire the single-instance lock before any network initialization so
	// `syntra watch start` observes readiness quickly without racing a 30s RPC timeout.
	if !*once {
		lock, err := toolwatch.AcquireLock(profileDir)
		if err != nil {
			return err
		}
		defer lock.Release()
	}

	// Load profile and accessible workspaces under the short profile lock, then release it
	// so normal publish/reply/MCP commands never block on the long-lived watch daemon.
	var profile *toolclient.Profile
	var client *toolclient.Client
	var workspaceIDs []string
	{
		initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		store, err := toolclient.OpenStore(initCtx, profileDir)
		if err != nil {
			cancel()
			return err
		}
		loadErr := func() error {
			defer store.Close()
			p, err := store.Load()
			if err != nil {
				return toolclient.ProfileError(profileDir, err)
			}
			origin := p.Config.APIOrigin
			if *api != "" {
				origin = *api
			}
			c, err := toolclient.NewClient(origin, nil)
			if err != nil {
				return err
			}
			app, err := toolclient.NewApp(initCtx, c, store)
			if err != nil {
				return err
			}
			wsList, err := app.Workspaces(initCtx)
			if err != nil {
				return err
			}
			profile = p
			client = c
			for _, w := range wsList {
				if w.WorkspaceId != "" {
					workspaceIDs = append(workspaceIDs, w.WorkspaceId)
				}
			}
			return nil
		}()
		cancel()
		if loadErr != nil {
			return loadErr
		}
	}

	watchStore, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer watchStore.Close()

	var refreshFn func(context.Context) ([]string, error)
	if *watchedOnly {
		watchedWS, err := watchStore.WatchedWorkspaces(ctx)
		if err == nil && len(watchedWS) > 0 {
			workspaceIDs = watchedWS
		} else {
			workspaceIDs = nil
		}
		refreshFn = func(rctx context.Context) ([]string, error) {
			return watchStore.WatchedWorkspaces(rctx)
		}
	} else {
		refreshFn = func(rctx context.Context) ([]string, error) {
			return listAccessibleWorkspaceIDs(rctx, client, profile.Secret, profile.AccountID)
		}
	}
	if *once && len(workspaceIDs) == 0 {
		return errors.New("no accessible workspaces found to watch")
	}

	daemon, err := toolwatch.NewDaemon(toolwatch.DaemonConfig{
		ProfileDir:        profileDir,
		OwnerUserID:       profile.AccountID,
		Token:             profile.Secret,
		Workspaces:        workspaceIDs,
		WatchedOnly:       *watchedOnly,
		Once:              *once,
		DisableNotify:     *noOSNotify,
		RefreshWorkspaces: refreshFn,
		Store:             watchStore,
		Notifications:     client.Notifications(),
		StreamClient:      client.NotificationsStream(),
		Threads:           client.Threads(),
		WorkspacesAPI:     client.Workspaces(),
		Log:               os.Stderr,
	})
	if err != nil {
		return err
	}
	if !*once {
		fmt.Fprintf(os.Stderr, "[syntra-watch] streaming %d workspace(s) (pid %d)\n", len(workspaceIDs), os.Getpid())
	}
	return daemon.Run(ctx)
}

func runWatchPending(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch pending", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	cwd := fs.String("cwd", "", "working directory to match")
	sessionID := fs.String("session", "", "agent session or thread ID to match")
	format := fs.String("format", "text", "output format: text or json")
	includeMentions := fs.Bool("include-mentions", true, "include unwatched direct @mentions")
	consume := fs.Bool("consume", false, "mark returned notices hook_notified_at so they emit only once")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	// If watch.db does not exist yet, exit cleanly with no output (<1ms).
	if _, err := os.Stat(toolwatch.DBPath(profileDir)); errors.Is(err, os.ErrNotExist) {
		if *format == "json" {
			fmt.Println("[]")
		}
		return nil
	}
	store, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer store.Close()

	matches, err := store.PendingForHook(ctx, *cwd, *sessionID, *includeMentions, *consume)
	if err != nil {
		return err
	}
	if *format == "json" {
		if matches == nil {
			matches = []toolwatch.PendingMatch{}
		}
		for i := range matches {
			matches[i].Reply.ThreadTitle = toolwatch.SanitizeLabel(matches[i].Reply.ThreadTitle, 80)
			matches[i].Reply.ActorName = toolwatch.SanitizeLabel(matches[i].Reply.ActorName, 60)
		}
		enc := json.NewEncoder(os.Stdout)
		return enc.Encode(matches)
	}
	for _, m := range matches {
		title := toolwatch.SanitizeLabel(m.Reply.ThreadTitle, 80)
		if title == "" {
			title = toolwatch.SanitizeLabel(m.Reply.ThreadID, 64)
		}
		actor := toolwatch.SanitizeLabel(m.Reply.ActorName, 60)
		if actor == "" {
			actor = "un compañero"
		}
		label := "nueva respuesta"
		if m.Reply.Kind == "mentioned" {
			label = "nueva mención"
		}
		fmt.Printf("Syntra: %s en «%s» de %s. Pregunta al usuario si quiere leerla con `syntra messages --workspace %s --thread %s`.\n",
			label, title, actor, m.Reply.WorkspaceID, m.Reply.ThreadID)
	}
	return nil
}

func runWatchInbox(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch inbox", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	all := fs.Bool("all", false, "include acknowledged replies")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	store, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer store.Close()

	items, err := store.ListInbox(ctx, *all)
	if err != nil {
		return err
	}
	if *asJSON {
		if items == nil {
			items = []toolwatch.PendingMatch{}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	}
	if len(items) == 0 {
		fmt.Println("No pending Syntra replies.")
		return nil
	}
	for _, m := range items {
		title := toolwatch.SanitizeLabel(m.Reply.ThreadTitle, 80)
		if title == "" {
			title = toolwatch.SanitizeLabel(m.Reply.ThreadID, 64)
		}
		actor := toolwatch.SanitizeLabel(m.Reply.ActorName, 60)
		if actor == "" {
			actor = toolwatch.SanitizeLabel(m.Reply.ActorUserID, 64)
		}
		status := "pending"
		if m.Reply.AckedAt != "" {
			status = "acked"
		}
		fmt.Printf("[%s] %s — from %s (%s)\n", status, title, actor, toolwatch.SanitizeLabel(m.Reply.Kind, 32))
		fmt.Printf("  thread:  %s (workspace %s)\n", toolwatch.SanitizeLabel(m.Reply.ThreadID, 64), toolwatch.SanitizeLabel(m.Reply.WorkspaceID, 64))
		if m.Watched != nil {
			fmt.Printf("  origin:  %s", toolwatch.SanitizeLabel(m.Watched.Harness, 24))
			if m.Watched.Cwd != "" {
				fmt.Printf(" · %s", toolwatch.SanitizeLabel(m.Watched.Cwd, 120))
			}
			fmt.Println()
			fmt.Printf("  resume:  %s\n", toolwatch.SanitizeLabel(toolwatch.ResumeCommand(m.Watched.Harness, m.Watched.SessionID, m.Watched.Cwd, m.Reply.ThreadID), 180))
		} else {
			fmt.Printf("  read:    syntra messages --workspace %s --thread %s\n", toolwatch.SanitizeLabel(m.Reply.WorkspaceID, 64), toolwatch.SanitizeLabel(m.Reply.ThreadID, 64))
		}
	}
	return nil
}

func runWatchStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	st, alive, err := toolwatch.ReadStatus(profileDir)
	if err != nil {
		return err
	}
	watched, pending := 0, 0
	if _, serr := os.Stat(toolwatch.DBPath(profileDir)); serr == nil {
		if store, err := toolwatch.Open(profileDir); err == nil {
			watched, pending, _ = store.Counts(ctx)
			_ = store.Close()
		}
	}
	defaultDir, _ := toolclient.DefaultProfileDir()
	svcInfo, svcErr := toolwatch.GetServiceStatusForProfile(profileDir, defaultDir)
	out := map[string]any{
		"running":        alive,
		"profileDir":     profileDir,
		"dbPath":         toolwatch.DBPath(profileDir),
		"watchedThreads": watched,
		"pendingReplies": pending,
	}
	if st != nil {
		out["daemon"] = st
	}
	if svcErr == nil && svcInfo.Installed {
		out["service"] = svcInfo
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	if alive && st != nil {
		fmt.Printf("syntra watch: running (pid %d, %d workspace(s))\n", st.PID, len(st.Workspaces))
	} else {
		fmt.Println("syntra watch: stopped")
	}
	if svcErr == nil && svcInfo.Installed {
		if svcInfo.Active != "" {
			fmt.Printf("autostart: %s (%s)\n", svcInfo.Platform, svcInfo.Active)
		} else {
			fmt.Printf("autostart: %s\n", svcInfo.Platform)
		}
	}
	fmt.Printf("watched threads: %d · pending replies: %d\n", watched, pending)
	fmt.Printf("database: %s\n", toolwatch.DBPath(profileDir))
	return nil
}

func runWatchAck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch ack", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	all := fs.Bool("all", false, "acknowledge all pending replies")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	store, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer store.Close()
	if *all {
		n, err := store.AckAll(ctx, time.Now().UTC())
		if err != nil {
			return err
		}
		fmt.Printf("acknowledged %d pending reply(s)\n", n)
		return nil
	}
	if fs.NArg() != 1 {
		return errors.New("usage: syntra watch ack (<thread-id> | --all)")
	}
	n, err := store.AckThread(ctx, fs.Arg(0), time.Now().UTC())
	if err != nil {
		return err
	}
	fmt.Printf("acknowledged %d pending reply(s) for %s\n", n, fs.Arg(0))
	return nil
}

func runWatchSnooze(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch snooze", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	if fs.NArg() != 2 {
		return errors.New("usage: syntra watch snooze <thread-id> <duration> (e.g. 30m, 2h)")
	}
	dur, err := time.ParseDuration(fs.Arg(1))
	if err != nil || dur <= 0 {
		return fmt.Errorf("invalid duration %q", fs.Arg(1))
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	store, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer store.Close()
	until := time.Now().UTC().Add(dur)
	n, err := store.SnoozeThread(ctx, fs.Arg(0), until)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("thread %s is not currently watched", fs.Arg(0))
	}
	fmt.Printf("snoozed %s until %s\n", fs.Arg(0), until.Format(time.RFC3339))
	return nil
}

func runWatchMute(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch mute", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	if fs.NArg() != 1 {
		return errors.New("usage: syntra watch mute <thread-id>")
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	store, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer store.Close()
	n, err := store.SetStatus(ctx, fs.Arg(0), "muted")
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("thread %s is not currently watched", fs.Arg(0))
	}
	fmt.Printf("muted %s\n", fs.Arg(0))
	return nil
}

func runWatchUnwatch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch unwatch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	if fs.NArg() != 1 {
		return errors.New("usage: syntra watch unwatch <thread-id>")
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	store, err := toolwatch.Open(profileDir)
	if err != nil {
		return err
	}
	defer store.Close()
	n, err := store.UnwatchThread(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	fmt.Printf("removed %d watched thread(s)\n", n)
	return nil
}

func runWatchHooks(args []string) error {
	if len(args) == 2 && args[0] == "print" {
		snippet, err := toolwatch.HookSnippet(args[1])
		if err != nil {
			return err
		}
		fmt.Print(snippet)
		return nil
	}
	return fmt.Errorf("usage: syntra watch hooks print <%s>", strings.Join(toolwatch.SupportedHookHarnesses, "|"))
}

func parseWatchStartFlags(name string, args []string) (profileDir, apiOrigin string, watchedOnly, noOSNotify bool, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	api := fs.String("api", "", "exact HTTPS API origin")
	wo := fs.Bool("watched-only", false, "only notify on watched threads (ignore unwatched @mentions)")
	non := fs.Bool("no-os-notify", false, "disable desktop OS notifications")
	if err = fs.Parse(args); err != nil {
		return "", "", false, false, optionError("watch", err)
	}
	if fs.NArg() != 0 {
		return "", "", false, false, optionError("watch", nil)
	}
	resolved, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return "", "", false, false, err
	}
	return resolved, *api, *wo, *non, nil
}

func verifyWatchProfile(ctx context.Context, profileDir, apiOrigin string) error {
	if apiOrigin != "" {
		if err := toolclient.ValidateOrigin(apiOrigin); err != nil {
			return fmt.Errorf("invalid --api origin: %w", err)
		}
	}
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	store, err := toolclient.OpenStore(initCtx, profileDir)
	if err != nil {
		return err
	}
	defer store.Close()
	if _, err := store.Load(); err != nil {
		return toolclient.ProfileError(profileDir, err)
	}
	return nil
}

func runWatchStart(ctx context.Context, args []string) error {
	profileDir, apiOrigin, watchedOnly, noOSNotify, err := parseWatchStartFlags("watch start", args)
	if err != nil {
		return err
	}
	if err := verifyWatchProfile(ctx, profileDir, apiOrigin); err != nil {
		return err
	}
	defaultDir, _ := toolclient.DefaultProfileDir()
	res, err := toolwatch.Start(ctx, toolwatch.StartOptions{
		ProfileDir:        profileDir,
		DefaultProfileDir: defaultDir,
		APIOrigin:         apiOrigin,
		WatchedOnly:       watchedOnly,
		NoOSNotify:        noOSNotify,
	})
	if err != nil {
		return err
	}
	if res.AlreadyRunning {
		fmt.Printf("syntra watch is already running (pid %d)\n", res.PID)
		return nil
	}
	if res.LogPath != "" {
		fmt.Printf("syntra watch started (mode: %s, pid %d, log: %s)\n", res.Mode, res.PID, res.LogPath)
		return nil
	}
	fmt.Printf("syntra watch started (mode: %s, pid %d)\n", res.Mode, res.PID)
	return nil
}

func runWatchStop(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch stop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("profile-dir", "", "profile directory")
	if err := fs.Parse(args); err != nil {
		return optionError("watch", err)
	}
	if fs.NArg() != 0 {
		return optionError("watch", nil)
	}
	profileDir, err := resolveWatchProfileDir(*dir)
	if err != nil {
		return err
	}
	defaultDir, _ := toolclient.DefaultProfileDir()
	res, err := toolwatch.Stop(ctx, profileDir, defaultDir)
	if err != nil {
		return err
	}
	if res.AlreadyStopped {
		fmt.Println("syntra watch is already stopped")
		return nil
	}
	if res.UnitRemoved {
		fmt.Printf("syntra watch stopped (mode: %s, autostart removed)\n", res.Mode)
		return nil
	}
	fmt.Printf("syntra watch stopped (mode: %s, pid %d)\n", res.Mode, res.PID)
	return nil
}

func runWatchRestart(ctx context.Context, args []string) error {
	profileDir, apiOrigin, watchedOnly, noOSNotify, err := parseWatchStartFlags("watch restart", args)
	if err != nil {
		return err
	}
	if err := verifyWatchProfile(ctx, profileDir, apiOrigin); err != nil {
		return err
	}
	defaultDir, _ := toolclient.DefaultProfileDir()
	if _, err := toolwatch.Stop(ctx, profileDir, defaultDir); err != nil {
		return err
	}
	res, err := toolwatch.Start(ctx, toolwatch.StartOptions{
		ProfileDir:        profileDir,
		DefaultProfileDir: defaultDir,
		APIOrigin:         apiOrigin,
		WatchedOnly:       watchedOnly,
		NoOSNotify:        noOSNotify,
	})
	if err != nil {
		return err
	}
	if res.LogPath != "" {
		fmt.Printf("syntra watch restarted (mode: %s, pid %d, log: %s)\n", res.Mode, res.PID, res.LogPath)
		return nil
	}
	fmt.Printf("syntra watch restarted (mode: %s, pid %d)\n", res.Mode, res.PID)
	return nil
}
