package toolwatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	lockFileName   = "watch.lock"
	statusFileName = "watch.status.json"
)

// DaemonStatus is persisted in watch.status.json for `syntra watch status`.
type DaemonStatus struct {
	PID         int       `json:"pid"`
	StartedAt   time.Time `json:"startedAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	Workspaces  []string  `json:"workspaces"`
	Connected   bool      `json:"connected"`
	LastError   string    `json:"lastError,omitempty"`
	WatchedOnly bool      `json:"watchedOnly"`
}

// DaemonLock holds an OS advisory/exclusive file lock enforcing a single running
// `syntra watch` instance per profileDir.
type DaemonLock struct {
	file *os.File
	path string
}

// CanonicalProfileDir converts dir to a cleaned absolute path and resolves
// symlinks when the directory (or its parent) exists.
func CanonicalProfileDir(dir string) (string, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return "", errors.New("profile directory is required")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		return filepath.Clean(resolved), nil
	}
	if resolvedParent, rerr := filepath.EvalSymlinks(filepath.Dir(abs)); rerr == nil {
		return filepath.Join(resolvedParent, filepath.Base(abs)), nil
	}
	return filepath.Clean(abs), nil
}

// WriteStatus atomically writes watch.status.json inside profileDir.
func WriteStatus(profileDir string, st DaemonStatus) error {
	st.UpdatedAt = time.Now().UTC()
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(profileDir, fmt.Sprintf(".watch-status-%d.tmp", os.Getpid()))
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(profileDir, statusFileName))
}

// ReadStatus loads watch.status.json and reports whether a daemon currently holds watch.lock.
func ReadStatus(profileDir string) (*DaemonStatus, bool, error) {
	pid, held := ReadLockedPID(profileDir)
	raw, err := os.ReadFile(filepath.Join(profileDir, statusFileName))
	if errors.Is(err, os.ErrNotExist) {
		if held {
			return &DaemonStatus{PID: pid, Connected: true}, true, nil
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, held, err
	}
	var st DaemonStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, held, err
	}
	if held && st.PID <= 0 && pid > 0 {
		st.PID = pid
	}
	return &st, held, nil
}

// isWatchCmdline strictly checks NUL-separated /proc/<pid>/cmdline bytes so
// unrelated tools (e.g. `watch -n 1 ls`, `tail -f watch.log`, `vim watch.go`)
// are never signalled if a PID is reused. Kept platform-agnostic so unit tests
// build cleanly across Windows and Unix.
func isWatchCmdline(raw []byte) bool {
	var argv []string
	for _, part := range strings.Split(string(raw), "\x00") {
		if part != "" {
			argv = append(argv, part)
		}
	}
	if len(argv) < 2 {
		return false
	}
	base := strings.ToLower(filepath.Base(argv[0]))
	if strings.Contains(base, "syntra") {
		for _, arg := range argv[1:] {
			if arg == "watch" {
				return true
			}
		}
		return false
	}
	if strings.HasSuffix(base, ".test") {
		for _, arg := range argv[1:] {
			if strings.Contains(arg, "TestHelperWatchProcess") {
				return true
			}
		}
	}
	return false
}
