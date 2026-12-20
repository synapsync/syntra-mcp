package toolwatch

import (
	"context"
	"encoding/xml"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestHelperWatchProcess acts as a lightweight background watcher subprocess
// for TestStartAndStopDetachedLifecycle without needing a live API server.
func TestHelperWatchProcess(t *testing.T) {
	dir := ""
	hang := false
	for i := 0; i < len(os.Args)-1; i++ {
		if os.Args[i] == "--" {
			dir = os.Args[i+1]
			if i+2 < len(os.Args) && os.Args[i+2] == "hang" {
				hang = true
			}
			break
		}
	}
	if dir == "" {
		return
	}
	if hang {
		_ = os.WriteFile(filepath.Join(dir, "hung.started"), []byte("1"), 0o600)
		time.Sleep(30 * time.Second)
		return
	}
	lock, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("helper AcquireLock: %v", err)
	}
	defer lock.Release()

	_ = WriteStatus(dir, DaemonStatus{
		PID:        os.Getpid(),
		StartedAt:  time.Now().UTC(),
		Workspaces: []string{"ws-test"},
		Connected:  true,
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
}

func TestStartAndStopDetachedLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM helper lifecycle test runs on Unix")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	opts := StartOptions{
		BinaryPath:    os.Args[0],
		ProfileDir:    dir,
		ForceDetached: true,
		WaitTimeout:   3 * time.Second,
		ExtraArgs:     []string{"-test.run=^TestHelperWatchProcess$", "--", dir},
	}

	res1, err := Start(ctx, opts)
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	t.Cleanup(func() {
		_, _ = Stop(context.Background(), dir, "")
	})
	if !res1.Running || res1.AlreadyRunning || res1.Mode != "background" || res1.PID <= 0 {
		t.Fatalf("unexpected first Start result: %+v", res1)
	}

	// Idempotent second Start must report AlreadyRunning with the same PID.
	res2, err := Start(ctx, opts)
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if !res2.Running || !res2.AlreadyRunning || res2.PID != res1.PID {
		t.Fatalf("unexpected second Start result: %+v (first pid %d)", res2, res1.PID)
	}

	st, alive, err := ReadStatus(dir)
	if err != nil || !alive || st == nil || st.PID != res1.PID {
		t.Fatalf("ReadStatus while running = (st=%+v, alive=%v, err=%v)", st, alive, err)
	}

	stop1, err := Stop(ctx, dir, "")
	if err != nil {
		t.Fatalf("first Stop: %v", err)
	}
	if !stop1.Stopped || stop1.AlreadyStopped || stop1.PID != res1.PID {
		t.Fatalf("unexpected first Stop result: %+v", stop1)
	}

	_, aliveAfter, err := ReadStatus(dir)
	if err != nil || aliveAfter {
		t.Fatalf("expected alive=false after Stop, got alive=%v err=%v", aliveAfter, err)
	}

	// Idempotent second Stop must report AlreadyStopped.
	stop2, err := Stop(ctx, dir, "")
	if err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if !stop2.AlreadyStopped || stop2.Stopped {
		t.Fatalf("unexpected second Stop result: %+v", stop2)
	}
}

func TestStartDetachedKillsHungChildOnTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix timeout kill test")
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := Start(ctx, StartOptions{
		BinaryPath:    os.Args[0],
		ProfileDir:    dir,
		ForceDetached: true,
		WaitTimeout:   250 * time.Millisecond,
		ExtraArgs:     []string{"-test.run=^TestHelperWatchProcess$", "--", dir, "hang"},
	})
	if err == nil {
		_, _ = Stop(context.Background(), dir, "")
		t.Fatal("expected Start timeout error for hung helper")
	}
	if !strings.Contains(err.Error(), "did not acquire lock") {
		t.Fatalf("unexpected timeout error: %v", err)
	}
	if _, alive, _ := ReadStatus(dir); alive {
		t.Fatal("hung helper should not remain running after timeout")
	}
}

func TestServiceUnitAndPlistEscaping(t *testing.T) {
	opts := StartOptions{
		ProfileDir:  `/home/u&me/<cfg>/$VAR`,
		APIOrigin:   `https://api.example.test`,
		WatchedOnly: true,
		NoOSNotify:  true,
	}
	bin := `/opt/my "syntra"/bin%1/$HOME/syntra`
	unit := renderSystemdUnit(bin, opts)
	if !strings.Contains(unit, "RestartPreventExitStatus=78") {
		t.Fatalf("systemd unit missing RestartPreventExitStatus=78:\n%s", unit)
	}
	if !strings.Contains(unit, `"/opt/my \"syntra\"/bin%%1/$$HOME/syntra" "watch" "run"`) {
		t.Fatalf("systemd unit did not quote/escape binary and watch run args:\n%s", unit)
	}
	if !strings.Contains(unit, `"--profile-dir" "/home/u&me/<cfg>/$$VAR"`) {
		t.Fatalf("systemd unit did not escape $ in profile path:\n%s", unit)
	}
	if !strings.Contains(unit, `"--no-os-notify"`) || !strings.Contains(unit, `"--watched-only"`) {
		t.Fatalf("systemd unit missing watch flags:\n%s", unit)
	}
	extracted, ok := extractUnitProfileDir(unit)
	if !ok || extracted != opts.ProfileDir {
		t.Fatalf("extractUnitProfileDir round-trip = (%q, %v), want (%q, true)", extracted, ok, opts.ProfileDir)
	}
	if !unitMatchesProfile(unit, opts.ProfileDir, `/home/default`) {
		t.Fatal("systemd unit with $VAR should match its own profile")
	}

	plist, err := renderLaunchdPlist(bin, opts)
	if err != nil {
		t.Fatalf("renderLaunchdPlist: %v", err)
	}
	if err := xml.Unmarshal([]byte(plist), new(struct{})); err != nil {
		t.Fatalf("launchd plist is not valid XML: %v\n%s", err, plist)
	}
	if !strings.Contains(plist, "&amp;") || !strings.Contains(plist, "&lt;cfg&gt;") {
		t.Fatalf("launchd plist missing XML escapes:\n%s", plist)
	}
	if !strings.Contains(plist, "SYNTRA_WATCH_LAUNCHD") {
		t.Fatalf("launchd plist missing SYNTRA_WATCH_LAUNCHD env var:\n%s", plist)
	}
	if !strings.Contains(plist, "<string>run</string>") {
		t.Fatalf("launchd plist missing watch run subcommand:\n%s", plist)
	}
}

func TestUnitMatchesProfileSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test runs on Unix")
	}
	realDir := t.TempDir()
	linkParent := t.TempDir()
	linkDir := filepath.Join(linkParent, "syntra-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	unit := renderSystemdUnit(`/usr/bin/syntra`, StartOptions{ProfileDir: realDir})
	if !unitMatchesProfile(unit, linkDir, "") {
		t.Fatalf("symlink %s should match unit profile %s", linkDir, realDir)
	}
}

func TestUnitMatchesProfile(t *testing.T) {
	defaultDir := `/home/user/.config/syntra`
	defaultUnit := renderSystemdUnit(`/usr/bin/syntra`, StartOptions{})
	if !unitMatchesProfile(defaultUnit, defaultDir, defaultDir) {
		t.Fatal("default unit should match default profile")
	}
	if unitMatchesProfile(defaultUnit, `/tmp/custom-profile`, defaultDir) {
		t.Fatal("default unit must NOT match a custom temp profile")
	}

	customDir := `/tmp/my "space"%profile`
	customUnit := renderSystemdUnit(`/usr/bin/syntra`, StartOptions{ProfileDir: customDir})
	if !unitMatchesProfile(customUnit, customDir, defaultDir) {
		t.Fatal("custom systemd unit should match its own profile")
	}
	if unitMatchesProfile(customUnit, customDir+`-other`, defaultDir) {
		t.Fatal("custom systemd unit must NOT match a sibling prefix profile")
	}

	plistDir := `/Users/a&b/<syntra>`
	plist, err := renderLaunchdPlist(`/usr/local/bin/syntra`, StartOptions{ProfileDir: plistDir})
	if err != nil {
		t.Fatal(err)
	}
	if !unitMatchesProfile(plist, plistDir, defaultDir) {
		t.Fatal("custom launchd plist should match its own profile")
	}
	if unitMatchesProfile(plist, defaultDir, defaultDir) {
		t.Fatal("custom launchd plist must NOT match default profile")
	}
}

func TestIsWatchCmdline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("proc cmdline helper runs on Unix")
	}
	cases := []struct {
		name string
		argv []string
		want bool
	}{
		{"syntra-watch-run", []string{"/usr/local/bin/syntra", "watch", "run"}, true},
		{"syntra-watch", []string{"syntra", "watch"}, true},
		{"helper-test", []string{"/tmp/toolwatch.test", "-test.run=^TestHelperWatchProcess$", "--", "/tmp/d"}, true},
		{"unix-watch-cmd", []string{"/usr/bin/watch", "-n", "1", "ls"}, false},
		{"tail-watch-log", []string{"/usr/bin/tail", "-f", "watch.log"}, false},
		{"vim-watch-go", []string{"/usr/bin/vim", "watch.go"}, false},
		{"syntra-threads", []string{"/usr/local/bin/syntra", "threads"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(strings.Join(tc.argv, "\x00") + "\x00")
			if got := isWatchCmdline(raw); got != tc.want {
				t.Fatalf("isWatchCmdline(%v) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}
