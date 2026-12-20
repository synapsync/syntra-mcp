package toolwatch

import (
	"context"
	"fmt"
	"html"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const notifyExecTimeout = 5 * time.Second

// Notifier delivers a desktop notification for a newly detected Syntra reply.
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}

// SanitizeLabel removes control characters (including newlines/ANSI escapes),
// collapses consecutive whitespace, trims edges, and truncates to maxRunes.
func SanitizeLabel(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	if maxRunes > 0 && utf8.RuneCountInString(out) > maxRunes {
		runes := []rune(out)
		if maxRunes == 1 {
			return "…"
		}
		return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
	}
	return out
}

func escapeAppleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func escapeLinuxNotifyBody(body string) string {
	// Notification daemons (mako, dunst, GNOME) can parse body text as Pango/HTML markup.
	return html.EscapeString(body)
}

// OSNotifier dispatches desktop notifications via notify-send (Linux) or
// osascript (macOS). On unsupported platforms or headless machines without the
// binary, it degrades cleanly without failing the daemon.
type OSNotifier struct{}

func (OSNotifier) Notify(ctx context.Context, title, body string) error {
	title = SanitizeLabel(title, 80)
	body = SanitizeLabel(body, 160)
	if title == "" {
		title = "Syntra"
	}
	notifyCtx, cancel := context.WithTimeout(ctx, notifyExecTimeout)
	defer cancel()
	switch runtime.GOOS {
	case "linux":
		bin, err := exec.LookPath("notify-send")
		if err != nil {
			return nil
		}
		// Pass "--" so titles starting with "-" cannot inject notify-send flags (e.g. --wait),
		// and escape markup characters in body for daemons like mako/dunst/GNOME.
		return exec.CommandContext(notifyCtx, bin, "-a", "Syntra", "--", title, escapeLinuxNotifyBody(body)).Run()
	case "darwin":
		bin, err := exec.LookPath("osascript")
		if err != nil {
			return nil
		}
		script := fmt.Sprintf("display notification \"%s\" with title \"%s\"", escapeAppleScriptString(body), escapeAppleScriptString(title))
		return exec.CommandContext(notifyCtx, bin, "-e", script).Run()
	default:
		return nil
	}
}

// FormatOSNotification builds a short, metadata-only desktop alert (never includes message body).
func FormatOSNotification(reply PendingReply, watched *WatchedThread) (title, body string) {
	title = SanitizeLabel(reply.ThreadTitle, 80)
	if title == "" && watched != nil {
		title = SanitizeLabel(watched.ThreadTitle, 80)
	}
	if title == "" {
		title = "Syntra"
	}
	actor := SanitizeLabel(reply.ActorName, 60)
	if actor == "" {
		actor = "Alguien"
	}
	action := "respondió en Syntra"
	if reply.Kind == "mentioned" {
		action = "te mencionó en Syntra"
	}
	var meta []string
	if watched != nil {
		if watched.Harness != "" && watched.Harness != "cli" {
			meta = append(meta, SanitizeLabel(watched.Harness, 24))
		}
		if watched.Cwd != "" {
			meta = append(meta, SanitizeLabel(filepath.Base(watched.Cwd), 40))
		}
	}
	if len(meta) > 0 {
		return title, SanitizeLabel(fmt.Sprintf("%s %s (%s)", actor, action, strings.Join(meta, " · ")), 160)
	}
	return title, SanitizeLabel(fmt.Sprintf("%s %s", actor, action), 160)
}
