package toolwatch

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	systemdUnitName     = "syntra-watch.service"
	launchdLabelName    = "dev.syntra.watch"
	watchLogFileName    = "watch.log"
	maxWatchLogBytes    = 5 * 1024 * 1024
	defaultStartTimeout = 3 * time.Second
	defaultStopTimeout  = 3 * time.Second
	launchdRetryDelay   = 200 * time.Millisecond
)

// StartOptions configures starting the background reply watcher.
type StartOptions struct {
	BinaryPath        string
	ProfileDir        string
	DefaultProfileDir string
	APIOrigin         string
	WatchedOnly       bool
	NoOSNotify        bool
	ForceDetached     bool
	WaitTimeout       time.Duration
	ExtraArgs         []string
}

// StartResult describes the outcome of Start.
type StartResult struct {
	Mode           string `json:"mode,omitempty"` // systemd | launchd | background
	Running        bool   `json:"running"`
	AlreadyRunning bool   `json:"alreadyRunning,omitempty"`
	PID            int    `json:"pid,omitempty"`
	UnitPath       string `json:"unitPath,omitempty"`
	LogPath        string `json:"logPath,omitempty"`
}

// StopResult describes the outcome of Stop.
type StopResult struct {
	Stopped        bool   `json:"stopped"`
	AlreadyStopped bool   `json:"alreadyStopped,omitempty"`
	Mode           string `json:"mode,omitempty"`
	UnitRemoved    bool   `json:"unitRemoved,omitempty"`
	PID            int    `json:"pid,omitempty"`
}

// ServiceInfo describes the user background service installation state.
type ServiceInfo struct {
	Platform  string `json:"platform"`
	UnitPath  string `json:"unitPath"`
	Installed bool   `json:"installed"`
	Active    string `json:"active,omitempty"`
}

func serviceUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "linux":
		return filepath.Join(home, ".config", "systemd", "user", systemdUnitName), nil
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", launchdLabelName+".plist"), nil
	default:
		return "", fmt.Errorf("background service management is supported on Linux (systemd) and macOS (launchd), not %s", runtime.GOOS)
	}
}

func quoteSystemdArg(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	s = strings.ReplaceAll(s, `$`, `$$`)
	return `"` + s + `"`
}

func unquoteSystemdArgs(line string) []string {
	var args []string
	var cur strings.Builder
	inQuote := false
	inToken := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inQuote {
			if ch == '\\' && i+1 < len(line) {
				i++
				cur.WriteByte(line[i])
				continue
			}
			if (ch == '%' || ch == '$') && i+1 < len(line) && line[i+1] == ch {
				i++
				cur.WriteByte(ch)
				continue
			}
			if ch == '"' {
				inQuote = false
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inQuote = true
			inToken = true
			continue
		}
		if ch == ' ' || ch == '\t' {
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
			continue
		}
		if (ch == '%' || ch == '$') && i+1 < len(line) && line[i+1] == ch {
			i++
			cur.WriteByte(ch)
			inToken = true
			continue
		}
		cur.WriteByte(ch)
		inToken = true
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args
}

func watchRunArgs(opts StartOptions) []string {
	if len(opts.ExtraArgs) > 0 {
		return opts.ExtraArgs
	}
	args := []string{"watch", "run"}
	if opts.ProfileDir != "" {
		args = append(args, "--profile-dir", opts.ProfileDir)
	}
	if opts.APIOrigin != "" {
		args = append(args, "--api", opts.APIOrigin)
	}
	if opts.WatchedOnly {
		args = append(args, "--watched-only")
	}
	if opts.NoOSNotify {
		args = append(args, "--no-os-notify")
	}
	return args
}

func renderSystemdUnit(binaryPath string, opts StartOptions) string {
	parts := append([]string{binaryPath}, watchRunArgs(opts)...)
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = quoteSystemdArg(p)
	}
	return fmt.Sprintf(`[Unit]
Description=Syntra real-time reply watch daemon
After=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=5
RestartPreventExitStatus=%d

[Install]
WantedBy=default.target
`, strings.Join(quoted, " "), ExitAuthRevoked)
}

func renderLaunchdPlist(binaryPath string, opts StartOptions) (string, error) {
	parts := append([]string{binaryPath}, watchRunArgs(opts)...)
	var argLines strings.Builder
	for _, p := range parts {
		var esc bytes.Buffer
		if err := xml.EscapeText(&esc, []byte(p)); err != nil {
			return "", err
		}
		fmt.Fprintf(&argLines, "    <string>%s</string>\n", esc.String())
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>SYNTRA_WATCH_LAUNCHD</key>
    <string>1</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
</dict>
</plist>
`, launchdLabelName, argLines.String()), nil
}

func extractUnitProfileDir(content string) (string, bool) {
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "ExecStart=") {
			args := unquoteSystemdArgs(strings.TrimPrefix(line, "ExecStart="))
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--profile-dir" {
					return args[i+1], true
				}
			}
			return "", false
		}
	}
	if strings.Contains(content, "<plist") {
		var doc struct {
			Dict struct {
				Tokens []struct {
					XMLName xml.Name
					Value   string   `xml:",chardata"`
					Items   []string `xml:"string"`
				} `xml:",any"`
			} `xml:"dict"`
		}
		if err := xml.Unmarshal([]byte(content), &doc); err == nil {
			for i := 0; i < len(doc.Dict.Tokens)-1; i++ {
				if doc.Dict.Tokens[i].XMLName.Local == "key" && strings.TrimSpace(doc.Dict.Tokens[i].Value) == "ProgramArguments" &&
					doc.Dict.Tokens[i+1].XMLName.Local == "array" {
					items := doc.Dict.Tokens[i+1].Items
					for j := 0; j < len(items)-1; j++ {
						if items[j] == "--profile-dir" {
							return items[j+1], true
						}
					}
					return "", false
				}
			}
		}
	}
	return "", false
}

// unitMatchesProfile canonicalizes all paths before comparison so relative paths
// and symlinks resolve consistently and custom profiles never affect other units.
func unitMatchesProfile(content, profileDir, defaultProfileDir string) bool {
	canonProfile, err := CanonicalProfileDir(profileDir)
	if err != nil {
		canonProfile = filepath.Clean(profileDir)
	}
	unitProfile, hasProfile := extractUnitProfileDir(content)
	if hasProfile {
		canonUnit, err := CanonicalProfileDir(unitProfile)
		if err != nil {
			canonUnit = filepath.Clean(unitProfile)
		}
		return canonUnit == canonProfile
	}
	if defaultProfileDir == "" {
		return false
	}
	canonDefault, err := CanonicalProfileDir(defaultProfileDir)
	if err != nil {
		canonDefault = filepath.Clean(defaultProfileDir)
	}
	return canonProfile == canonDefault
}

func hasUserSystemd(ctx context.Context) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	ctl, err := exec.LookPath("systemctl")
	if err != nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(pctx, ctl, "--user", "show-environment").Run() == nil
}

func runCmdCombined(ctx context.Context, name string, args ...string) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s %s: %w (%s)", filepath.Base(name), strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", filepath.Base(name), strings.Join(args, " "), err)
	}
	return nil
}

func commandOutputWithTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) string {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, _ := exec.CommandContext(cctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func waitForLock(ctx context.Context, profileDir string, wantHeld bool, timeout time.Duration) (int, bool) {
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		pid, held := ReadLockedPID(profileDir)
		if held == wantHeld {
			return pid, true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return pid, false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func tailFile(path string, maxBytes int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > maxBytes {
		_, _ = f.Seek(-maxBytes, io.SeekEnd)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// Start launches syntra watch in the background, preferring the OS user service
// manager (systemd --user on Linux, launchd on macOS) and falling back to a
// detached background process when unavailable (headless containers, WSL, Windows).
func Start(ctx context.Context, opts StartOptions) (StartResult, error) {
	canonProfile, err := CanonicalProfileDir(opts.ProfileDir)
	if err != nil {
		return StartResult{}, err
	}
	opts.ProfileDir = canonProfile
	if opts.WaitTimeout <= 0 {
		opts.WaitTimeout = defaultStartTimeout
	}
	if pid, held := ReadLockedPID(opts.ProfileDir); held {
		return StartResult{Running: true, AlreadyRunning: true, PID: pid}, nil
	}
	if opts.BinaryPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return StartResult{}, err
		}
		opts.BinaryPath = exe
	}

	if !opts.ForceDetached && runtime.GOOS == "linux" && hasUserSystemd(ctx) {
		unitPath, err := serviceUnitPath()
		if err != nil {
			return StartResult{}, err
		}
		existing, statErr := os.ReadFile(unitPath)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return StartResult{}, fmt.Errorf("read existing systemd unit %s: %w", unitPath, statErr)
		}
		createdUnit := errors.Is(statErr, os.ErrNotExist)
		if statErr == nil && !unitMatchesProfile(string(existing), opts.ProfileDir, opts.DefaultProfileDir) {
			other, _ := extractUnitProfileDir(string(existing))
			if other == "" {
				other = opts.DefaultProfileDir
			}
			return StartResult{}, fmt.Errorf("a user systemd service is already configured for another profile (%s); stop it first or run `syntra watch run --profile-dir %s`", other, opts.ProfileDir)
		}
		if err := os.MkdirAll(filepath.Dir(unitPath), 0o700); err != nil {
			return StartResult{}, err
		}
		unit := renderSystemdUnit(opts.BinaryPath, opts)
		if err := os.WriteFile(unitPath, []byte(unit), 0o600); err != nil {
			return StartResult{}, err
		}
		ctl, err := exec.LookPath("systemctl")
		if err != nil {
			return StartResult{}, err
		}
		cleanupSystemd := func() {
			if !createdUnit {
				return
			}
			_ = runCmdCombined(context.Background(), ctl, "--user", "disable", "--now", systemdUnitName)
			_ = os.Remove(unitPath)
			_ = runCmdCombined(context.Background(), ctl, "--user", "daemon-reload")
		}
		if err := runCmdCombined(ctx, ctl, "--user", "daemon-reload"); err != nil {
			cleanupSystemd()
			return StartResult{}, err
		}
		if err := runCmdCombined(ctx, ctl, "--user", "enable", systemdUnitName); err != nil {
			cleanupSystemd()
			return StartResult{}, err
		}
		if err := runCmdCombined(ctx, ctl, "--user", "restart", systemdUnitName); err != nil {
			cleanupSystemd()
			return StartResult{}, err
		}
		pid, locked := waitForLock(ctx, opts.ProfileDir, true, opts.WaitTimeout)
		if !locked {
			state := commandOutputWithTimeout(context.Background(), 5*time.Second, ctl, "--user", "is-active", systemdUnitName)
			cleanupSystemd()
			return StartResult{}, fmt.Errorf("syntra watch service did not acquire lock within %s (state: %s); check `journalctl --user -u %s`", opts.WaitTimeout, state, systemdUnitName)
		}
		return StartResult{Mode: "systemd", Running: true, PID: pid, UnitPath: unitPath}, nil
	}

	if !opts.ForceDetached && runtime.GOOS == "darwin" {
		if ctl, err := exec.LookPath("launchctl"); err == nil {
			unitPath, err := serviceUnitPath()
			if err != nil {
				return StartResult{}, err
			}
			existing, statErr := os.ReadFile(unitPath)
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return StartResult{}, fmt.Errorf("read existing launchd plist %s: %w", unitPath, statErr)
			}
			createdUnit := errors.Is(statErr, os.ErrNotExist)
			if statErr == nil && !unitMatchesProfile(string(existing), opts.ProfileDir, opts.DefaultProfileDir) {
				other, _ := extractUnitProfileDir(string(existing))
				if other == "" {
					other = opts.DefaultProfileDir
				}
				return StartResult{}, fmt.Errorf("a launchd agent is already configured for another profile (%s); stop it first or run `syntra watch run --profile-dir %s`", other, opts.ProfileDir)
			}
			if err := os.MkdirAll(filepath.Dir(unitPath), 0o700); err != nil {
				return StartResult{}, err
			}
			plist, err := renderLaunchdPlist(opts.BinaryPath, opts)
			if err != nil {
				return StartResult{}, err
			}
			if err := os.WriteFile(unitPath, []byte(plist), 0o600); err != nil {
				return StartResult{}, err
			}
			domain := fmt.Sprintf("gui/%d", os.Getuid())
			cleanupLaunchd := func() {
				if !createdUnit {
					return
				}
				if err := runCmdCombined(context.Background(), ctl, "bootout", domain, unitPath); err != nil {
					_ = runCmdCombined(context.Background(), ctl, "unload", unitPath)
				}
				_ = os.Remove(unitPath)
			}
			_ = runCmdCombined(ctx, ctl, "bootout", domain, unitPath)
			time.Sleep(launchdRetryDelay)
			err = runCmdCombined(ctx, ctl, "bootstrap", domain, unitPath)
			if err != nil {
				time.Sleep(launchdRetryDelay)
				err = runCmdCombined(ctx, ctl, "bootstrap", domain, unitPath)
			}
			if err != nil {
				if err2 := runCmdCombined(ctx, ctl, "load", "-w", unitPath); err2 != nil {
					cleanupLaunchd()
					return StartResult{}, fmt.Errorf("launchd start failed: %v; fallback: %v", err, err2)
				}
			}
			pid, locked := waitForLock(ctx, opts.ProfileDir, true, opts.WaitTimeout)
			if !locked {
				cleanupLaunchd()
				return StartResult{}, fmt.Errorf("syntra watch LaunchAgent did not acquire lock within %s; inspect %s", opts.WaitTimeout, unitPath)
			}
			return StartResult{Mode: "launchd", Running: true, PID: pid, UnitPath: unitPath}, nil
		}
	}

	return startDetached(ctx, opts)
}

func openWatchLog(logPath string) (*os.File, error) {
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(logPath); err == nil && info.Size() > maxWatchLogBytes {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(logPath, flags, 0o600)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(logPath, 0o600)
	}
	return f, nil
}

func startDetached(ctx context.Context, opts StartOptions) (StartResult, error) {
	if err := os.MkdirAll(opts.ProfileDir, 0o700); err != nil {
		return StartResult{}, err
	}
	logPath := filepath.Join(opts.ProfileDir, watchLogFileName)
	logFile, err := openWatchLog(logPath)
	if err != nil {
		return StartResult{}, fmt.Errorf("open watch log: %w", err)
	}
	cmd := exec.Command(opts.BinaryPath, watchRunArgs(opts)...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detachCommand(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return StartResult{}, fmt.Errorf("start watch process: %w", err)
	}
	_ = logFile.Close()

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.Now().Add(opts.WaitTimeout)
	for {
		if pid, held := ReadLockedPID(opts.ProfileDir); held {
			if pid <= 0 {
				pid = cmd.Process.Pid
			}
			// Do not call Process.Release while the cmd.Wait goroutine owns reaping.
			return StartResult{
				Mode:    "background",
				Running: true,
				PID:     pid,
				LogPath: logPath,
			}, nil
		}
		select {
		case err := <-exited:
			detail := tailFile(logPath, 512)
			if detail != "" {
				return StartResult{}, fmt.Errorf("syntra watch exited before ready (%v): %s", err, detail)
			}
			return StartResult{}, fmt.Errorf("syntra watch exited before ready (%v)", err)
		default:
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			killDetachedProcess(cmd)
			detail := tailFile(logPath, 512)
			if detail != "" {
				return StartResult{}, fmt.Errorf("syntra watch did not acquire lock within %s (log: %s): %s", opts.WaitTimeout, logPath, detail)
			}
			return StartResult{}, fmt.Errorf("syntra watch did not acquire lock within %s (log: %s)", opts.WaitTimeout, logPath)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// Stop stops the running watcher for profileDir and removes its user-level
// autostart service unit when that unit matches profileDir.
func Stop(ctx context.Context, profileDir, defaultProfileDir string) (StopResult, error) {
	canonProfile, err := CanonicalProfileDir(profileDir)
	if err != nil {
		return StopResult{}, err
	}
	profileDir = canonProfile
	var res StopResult

	if unitPath, err := serviceUnitPath(); err == nil {
		if raw, rerr := os.ReadFile(unitPath); rerr == nil && unitMatchesProfile(string(raw), profileDir, defaultProfileDir) {
			switch runtime.GOOS {
			case "linux":
				if hasUserSystemd(ctx) {
					if ctl, err := exec.LookPath("systemctl"); err == nil {
						_ = runCmdCombined(ctx, ctl, "--user", "disable", "--now", systemdUnitName)
					}
				}
				if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return StopResult{}, err
				}
				if hasUserSystemd(ctx) {
					if ctl, err := exec.LookPath("systemctl"); err == nil {
						_ = runCmdCombined(ctx, ctl, "--user", "daemon-reload")
					}
				}
				res.Mode = "systemd"
				res.UnitRemoved = true
				res.Stopped = true
			case "darwin":
				if ctl, err := exec.LookPath("launchctl"); err == nil {
					domain := fmt.Sprintf("gui/%d", os.Getuid())
					if err := runCmdCombined(ctx, ctl, "bootout", domain, unitPath); err != nil {
						_ = runCmdCombined(ctx, ctl, "unload", unitPath)
					}
				}
				if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return StopResult{}, err
				}
				res.Mode = "launchd"
				res.UnitRemoved = true
				res.Stopped = true
			}
		}
	}

	if pid, held := ReadLockedPID(profileDir); held {
		res.PID = pid
		if pid > 1 {
			if err := stopLockedProcess(pid); err != nil {
				return StopResult{}, err
			}
		}
		if _, released := waitForLock(ctx, profileDir, false, defaultStopTimeout); !released {
			return StopResult{}, fmt.Errorf("syntra watch (pid %d) did not stop within %s", pid, defaultStopTimeout)
		}
		res.Stopped = true
		if res.Mode == "" {
			res.Mode = "background"
		}
	}

	if !res.Stopped && !res.UnitRemoved {
		res.AlreadyStopped = true
	}
	return res, nil
}

// GetServiceStatusForProfile reports whether a user-level watch service unit
// matching profileDir is installed and active.
func GetServiceStatusForProfile(profileDir, defaultProfileDir string) (ServiceInfo, error) {
	unitPath, err := serviceUnitPath()
	if err != nil {
		return ServiceInfo{}, err
	}
	info := ServiceInfo{
		Platform: runtime.GOOS,
		UnitPath: unitPath,
	}
	raw, err := os.ReadFile(unitPath)
	if err != nil || !unitMatchesProfile(string(raw), profileDir, defaultProfileDir) {
		return info, nil
	}
	info.Installed = true
	if runtime.GOOS == "linux" {
		if ctl, err := exec.LookPath("systemctl"); err == nil {
			info.Active = commandOutputWithTimeout(context.Background(), 3*time.Second, ctl, "--user", "is-active", systemdUnitName)
		}
	}
	return info, nil
}
