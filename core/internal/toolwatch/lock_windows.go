//go:build windows

package toolwatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// Lock a byte far past the PID text at offset 0 because Win32 LockFileEx
	// locks are mandatory and would otherwise block ReadLockedPID from reading byte 0.
	windowsLockOffset  uint32 = 1 << 30
	lockAcquireRetries        = 5
	lockAcquireDelay          = 20 * time.Millisecond
	pidReadRetries            = 5
	pidReadDelay              = 10 * time.Millisecond
)

// AcquireLock opens watch.lock and takes a non-blocking exclusive LockFileEx lock.
func AcquireLock(profileDir string) (*DaemonLock, error) {
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(profileDir, lockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open watch lock: %w", err)
	}
	ol := windows.Overlapped{Offset: windowsLockOffset}
	for attempt := 0; attempt < lockAcquireRetries; attempt++ {
		err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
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

// Release releases the LockFileEx lock and closes the file handle.
func (l *DaemonLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	ol := windows.Overlapped{Offset: windowsLockOffset}
	_ = windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &ol)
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
	ol := windows.Overlapped{Offset: windowsLockOffset}
	// Use a shared lock probe so concurrent status/start checks never falsely
	// report each other as a running daemon (the real daemon holds LOCKFILE_EXCLUSIVE_LOCK).
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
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
		_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
	}
	return 0, false
}

func lockHeld(profileDir string) bool {
	_, held := ReadLockedPID(profileDir)
	return held
}

// stopLockedProcess hard-terminates the daemon process on Windows because
// DETACHED_PROCESS consoles cannot receive graceful SIGTERM signals.
func stopLockedProcess(pid int) error {
	if pid <= 1 || pid == os.Getpid() {
		return fmt.Errorf("refusing to signal invalid watch pid %d", pid)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find watch pid %d: %w", pid, err)
	}
	if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stop watch pid %d: %w", pid, err)
	}
	return nil
}
