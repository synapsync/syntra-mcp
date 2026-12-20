//go:build !windows

package toolwatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	lockAcquireRetries = 5
	lockAcquireDelay   = 20 * time.Millisecond
	pidReadRetries     = 5
	pidReadDelay       = 10 * time.Millisecond
)

// AcquireLock opens watch.lock and takes a non-blocking exclusive flock.
// The lock file is intentionally never unlinked so concurrent starters always
// synchronize on the same inode.
func AcquireLock(profileDir string) (*DaemonLock, error) {
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(profileDir, lockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open watch lock: %w", err)
	}
	for attempt := 0; attempt < lockAcquireRetries; attempt++ {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("acquire watch lock: %w", err)
		}
		if attempt < lockAcquireRetries-1 {
			time.Sleep(lockAcquireDelay)
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, errors.New("syntra watch is already running")
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	_ = f.Sync()
	return &DaemonLock{file: f, path: path}, nil
}

// Release releases the advisory flock and closes the lock file descriptor.
func (l *DaemonLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

// ReadLockedPID probes watch.lock and reports whether another process holds it,
// along with the recorded PID when available.
func ReadLockedPID(profileDir string) (int, bool) {
	path := filepath.Join(profileDir, lockFileName)
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	// Use a shared lock probe so concurrent status/start checks never falsely
	// report each other as a running daemon (the real daemon holds LOCK_EX).
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		buf := make([]byte, 32)
		var pid int
		for attempt := 0; attempt < pidReadRetries; attempt++ {
			_, _ = f.Seek(0, 0)
			n, _ := f.Read(buf)
			pid, _ = strconv.Atoi(strings.TrimSpace(string(buf[:n])))
			if pid > 0 {
				break
			}
			time.Sleep(pidReadDelay)
		}
		return pid, true
	}
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	return 0, false
}

func lockHeld(profileDir string) bool {
	_, held := ReadLockedPID(profileDir)
	return held
}

func stopLockedProcess(pid int) error {
	if pid <= 1 || pid == os.Getpid() {
		return fmt.Errorf("refusing to signal invalid watch pid %d", pid)
	}
	switch runtime.GOOS {
	case "linux":
		if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && len(raw) > 0 {
			if !isWatchCmdline(raw) {
				return fmt.Errorf("refusing to signal pid %d: process command line does not look like syntra watch", pid)
			}
		}
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		out, err := exec.CommandContext(ctx, "ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
		cancel()
		if err == nil {
			low := strings.ToLower(strings.TrimSpace(string(out)))
			if low != "" && !(strings.Contains(low, "syntra") && strings.Contains(low, "watch")) && !strings.Contains(low, "testhelperwatchprocess") {
				return fmt.Errorf("refusing to signal pid %d: process command does not look like syntra watch", pid)
			}
		}
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("stop watch pid %d: %w", pid, err)
	}
	return nil
}
