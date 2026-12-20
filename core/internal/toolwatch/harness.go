package toolwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LocalContext describes the local harness, session, working directory, and
// model that initiated a Syntra message.
type LocalContext struct {
	Harness   string
	SessionID string
	Cwd       string
	Model     string
}

// DetectContext inspects well-known harness environment variables and the
// current working directory. Explicit overrides take precedence.
func DetectContext(overrideHarness, overrideSessionID, overrideModel string) LocalContext {
	return DetectContextFromEnv(os.Getenv, os.Getwd, overrideHarness, overrideSessionID, overrideModel)
}

// DetectContextFromEnv is the testable core of DetectContext.
func DetectContextFromEnv(getenv func(string) string, getwd func() (string, error), overrideHarness, overrideSessionID, overrideModel string) LocalContext {
	var out LocalContext
	if getwd != nil {
		if dir, err := getwd(); err == nil {
			out.Cwd = filepath.Clean(dir)
		}
	}

	switch {
	case strings.TrimSpace(getenv("SYNTRA_HARNESS")) != "" || strings.TrimSpace(getenv("SYNTRA_SESSION_ID")) != "":
		out.Harness = strings.TrimSpace(getenv("SYNTRA_HARNESS"))
		if out.Harness == "" {
			out.Harness = "cli"
		}
		out.SessionID = strings.TrimSpace(getenv("SYNTRA_SESSION_ID"))
	case strings.TrimSpace(getenv("T3_THREAD_ID")) != "":
		out.Harness = "t3-code"
		out.SessionID = strings.TrimSpace(getenv("T3_THREAD_ID"))
	case strings.TrimSpace(getenv("T3_CODE_THREAD_ID")) != "":
		out.Harness = "t3-code"
		out.SessionID = strings.TrimSpace(getenv("T3_CODE_THREAD_ID"))
	case strings.TrimSpace(getenv("CLAUDE_SESSION_ID")) != "":
		out.Harness = "claude-code"
		out.SessionID = strings.TrimSpace(getenv("CLAUDE_SESSION_ID"))
	case strings.TrimSpace(getenv("CLAUDECODE")) != "":
		out.Harness = "claude-code"
	case strings.TrimSpace(getenv("CODEX_THREAD_ID")) != "":
		out.Harness = "codex"
		out.SessionID = strings.TrimSpace(getenv("CODEX_THREAD_ID"))
	case strings.TrimSpace(getenv("CODEX_SESSION_ID")) != "":
		out.Harness = "codex"
		out.SessionID = strings.TrimSpace(getenv("CODEX_SESSION_ID"))
	case strings.TrimSpace(getenv("OPENCODE_SESSION_ID")) != "":
		out.Harness = "opencode"
		out.SessionID = strings.TrimSpace(getenv("OPENCODE_SESSION_ID"))
	case strings.TrimSpace(getenv("OPENCODE")) != "":
		out.Harness = "opencode"
	default:
		out.Harness = "cli"
	}

	for _, key := range []string{"SYNTRA_MODEL", "CLAUDE_MODEL", "CODEX_MODEL", "OPENCODE_MODEL"} {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			out.Model = v
			break
		}
	}

	if v := strings.TrimSpace(overrideHarness); v != "" {
		out.Harness = v
	}
	if v := strings.TrimSpace(overrideSessionID); v != "" {
		out.SessionID = v
	}
	if v := strings.TrimSpace(overrideModel); v != "" {
		out.Model = v
	}
	return out
}

// ResumeCommand returns the best command or reference to resume the originating
// local agent session or open the thread.
func ResumeCommand(harness, sessionID, cwd, threadID string) string {
	sessionID = strings.TrimSpace(sessionID)
	cwd = strings.TrimSpace(cwd)
	prefix := ""
	if cwd != "" {
		prefix = fmt.Sprintf("cd %q && ", cwd)
	}
	switch strings.TrimSpace(harness) {
	case "claude-code":
		if sessionID != "" {
			return fmt.Sprintf("%sclaude --resume %s", prefix, sessionID)
		}
		return fmt.Sprintf("%sclaude --continue", prefix)
	case "codex":
		if sessionID != "" {
			return fmt.Sprintf("%scodex resume %s", prefix, sessionID)
		}
		return fmt.Sprintf("%scodex", prefix)
	case "opencode":
		if sessionID != "" {
			return fmt.Sprintf("%sopencode --session %s", prefix, sessionID)
		}
		return fmt.Sprintf("%sopencode", prefix)
	case "t3-code":
		if sessionID != "" {
			return fmt.Sprintf("T3 Code thread %s (cwd: %s)", sessionID, cwd)
		}
		return fmt.Sprintf("syntra thread %s", threadID)
	default:
		return fmt.Sprintf("syntra thread %s", threadID)
	}
}
