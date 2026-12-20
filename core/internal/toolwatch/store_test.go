package toolwatch

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestStoreLifecycleAndHookMatching(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if runtime.GOOS != "windows" {
		info, err := os.Stat(store.Path())
		if err != nil {
			t.Fatalf("stat db: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("db mode = %o, want 0600", mode)
		}
	}

	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if err := store.RecordSent(ctx, RecordSentInput{
		WorkspaceID: "ws-1",
		ThreadID:    "th-1",
		ThreadTitle: "API Contract",
		MessageID:   "msg-1",
		Revision:    1,
		Harness:     "claude-code",
		SessionID:   "sess-42",
		Cwd:         "/repo/syntra",
		Model:       "claude-sonnet",
		SentAt:      now,
	}); err != nil {
		t.Fatalf("RecordSent: %v", err)
	}

	w, ok, err := store.GetWatched(ctx, "ws-1", "th-1")
	if err != nil || !ok {
		t.Fatalf("GetWatched ok=%v err=%v", ok, err)
	}
	if w.Harness != "claude-code" || w.SessionID != "sess-42" || w.Status != "watching" {
		t.Fatalf("unexpected watched thread: %+v", w)
	}

	inserted, err := store.RecordPendingReply(ctx, PendingReply{
		WorkspaceID:          "ws-1",
		ThreadID:             "th-1",
		MessageID:            "msg-2",
		NotificationSequence: 10,
		Kind:                 "message_received",
		ActorUserID:          "user-bob",
		ActorName:            "Bob",
		ThreadTitle:          "API Contract",
		Source:               "watched",
		DetectedAt:           now.Add(time.Minute).Format(time.RFC3339Nano),
	})
	if err != nil || !inserted {
		t.Fatalf("RecordPendingReply inserted=%v err=%v", inserted, err)
	}
	// Duplicate insert must be ignored.
	insertedAgain, err := store.RecordPendingReply(ctx, PendingReply{
		WorkspaceID:          "ws-1",
		ThreadID:             "th-1",
		MessageID:            "msg-2",
		NotificationSequence: 10,
		Kind:                 "message_received",
		ActorUserID:          "user-bob",
		Source:               "watched",
	})
	if err != nil || insertedAgain {
		t.Fatalf("duplicate RecordPendingReply inserted=%v err=%v", insertedAgain, err)
	}

	// Hook query for another cwd returns nothing.
	other, err := store.PendingForHook(ctx, "/repo/other", "", false, false)
	if err != nil || len(other) != 0 {
		t.Fatalf("other cwd matches = %d, err = %v", len(other), err)
	}

	// Non-consuming hook matches subdirectory and stays repeatable until ack or consume.
	subMatches, err := store.PendingForHook(ctx, "/repo/syntra/apps/api", "", false, false)
	if err != nil || len(subMatches) != 1 {
		t.Fatalf("subdir non-consume matches = %d, err = %v", len(subMatches), err)
	}
	if subMatches[0].Reply.HookNotifiedAt != "" {
		t.Fatalf("non-consuming hook must not set hook_notified_at")
	}
	repeatMatches, err := store.PendingForHook(ctx, "/repo/syntra", "", false, false)
	if err != nil || len(repeatMatches) != 1 {
		t.Fatalf("second non-consuming hook should repeat, got %d (%v)", len(repeatMatches), err)
	}

	// Consuming hook returns once and marks hook_notified_at.
	matches, err := store.PendingForHook(ctx, "/repo/syntra", "", false, true)
	if err != nil || len(matches) != 1 {
		t.Fatalf("consuming match = %d, err = %v", len(matches), err)
	}
	if matches[0].Reply.ActorName != "Bob" || matches[0].Watched == nil || matches[0].Watched.SessionID != "sess-42" {
		t.Fatalf("unexpected match: %+v", matches[0])
	}
	matchesAgain, err := store.PendingForHook(ctx, "/repo/syntra", "", false, true)
	if err != nil || len(matchesAgain) != 0 {
		t.Fatalf("second consuming hook call should not repeat, got %d (%v)", len(matchesAgain), err)
	}

	// Inbox still shows it until acked.
	inbox, err := store.ListInbox(ctx, false)
	if err != nil || len(inbox) != 1 {
		t.Fatalf("inbox len = %d, err = %v", len(inbox), err)
	}
	if _, err := store.AckThread(ctx, "th-1", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("AckThread: %v", err)
	}
	inboxAfter, err := store.ListInbox(ctx, false)
	if err != nil || len(inboxAfter) != 0 {
		t.Fatalf("inbox after ack = %d, err = %v", len(inboxAfter), err)
	}

	// Empty workspace seed sets seeded=true even with sequence 0.
	if err := store.MarkSeeded(ctx, "ws-empty", 0); err != nil {
		t.Fatalf("MarkSeeded 0: %v", err)
	}
	emptySeq, emptySeeded, err := store.Cursor(ctx, "ws-empty")
	if err != nil || !emptySeeded || emptySeq != 0 {
		t.Fatalf("empty Cursor = (%d, %v, %v), want (0, true, nil)", emptySeq, emptySeeded, err)
	}

	// Unseeded workspace returns seeded=false.
	_, unseeded, err := store.Cursor(ctx, "ws-unseen")
	if err != nil || unseeded {
		t.Fatalf("unseen Cursor seeded=%v err=%v, want false", unseeded, err)
	}

	// Cursor is monotonic and marks seeded.
	if err := store.SetCursor(ctx, "ws-1", 42); err != nil {
		t.Fatalf("SetCursor 42: %v", err)
	}
	if err := store.SetCursor(ctx, "ws-1", 10); err != nil {
		t.Fatalf("SetCursor 10: %v", err)
	}
	cur, seeded, err := store.Cursor(ctx, "ws-1")
	if err != nil || !seeded || cur != 42 {
		t.Fatalf("Cursor = (%d, %v, %v), want (42, true, nil)", cur, seeded, err)
	}
}

func TestCwdMatchesRejectsRootAndPrefixBypass(t *testing.T) {
	if !cwdMatches("/repo/syntra/apps/api", "/repo/syntra") {
		t.Fatal("expected subdirectory to match watched root")
	}
	if cwdMatches("/repo/syntra-extra", "/repo/syntra") {
		t.Fatal("sibling prefix must not match watched root")
	}
	if cwdMatches("/repo/syntra", "/") {
		t.Fatal("filesystem root must not match arbitrary directories")
	}
}

func TestAcquireLockExclusionAndRelease(t *testing.T) {
	dir := t.TempDir()
	lock1, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("first AcquireLock: %v", err)
	}
	if _, alive, err := ReadStatus(dir); err != nil || !alive {
		t.Fatalf("expected lock to report alive=true, got alive=%v err=%v", alive, err)
	}
	if _, err := AcquireLock(dir); err == nil {
		t.Fatal("expected second concurrent AcquireLock to fail")
	}
	lock1.Release()
	if _, alive, err := ReadStatus(dir); err != nil || alive {
		t.Fatalf("expected released lock to report alive=false, got alive=%v err=%v", alive, err)
	}
	lock2, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	lock2.Release()
}

func TestSanitizeLabelAndAppleScriptEscaping(t *testing.T) {
	got := SanitizeLabel("Title\nwith\t\x1b[31mcontrol   chars", 80)
	if strings.ContainsAny(got, "\n\r\t\x1b") {
		t.Fatalf("SanitizeLabel leaked control chars: %q", got)
	}
	if got != "Title with [31mcontrol chars" {
		t.Fatalf("unexpected sanitized label: %q", got)
	}
	trunc := SanitizeLabel("abcdefghij", 5)
	if trunc != "abcd…" {
		t.Fatalf("unexpected truncated label: %q", trunc)
	}
	esc := escapeAppleScriptString(`say "hi" \ bye`)
	if esc != `say \"hi\" \\ bye` {
		t.Fatalf("unexpected AppleScript escape: %q", esc)
	}
	linuxBody := escapeLinuxNotifyBody(`<a href="x">A & B</a>`)
	if strings.ContainsAny(linuxBody, "<>") || !strings.Contains(linuxBody, "&amp;") {
		t.Fatalf("unexpected Linux notify body escape: %q", linuxBody)
	}
}

func TestHookSnippetsValidFormats(t *testing.T) {
	cc, err := HookSnippet("claude-code")
	if err != nil {
		t.Fatalf("claude-code snippet: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(cc), &parsed); err != nil {
		t.Fatalf("claude-code snippet must be valid JSON: %v\n%s", err, cc)
	}
	if !strings.Contains(cc, "--consume") {
		t.Fatalf("expected UserPromptSubmit to pass --consume:\n%s", cc)
	}

	oc, err := HookSnippet("opencode")
	if err != nil {
		t.Fatalf("opencode snippet: %v", err)
	}
	if strings.Contains(oc, `\x60`) {
		t.Fatalf("opencode snippet contains literal \\x60 escape:\n%s", oc)
	}
	if !strings.Contains(oc, "$`syntra watch pending --cwd ${directory}`.text()") {
		t.Fatalf("opencode snippet missing real template backticks:\n%s", oc)
	}

	for _, h := range SupportedHookHarnesses {
		out, err := HookSnippet(h)
		if err != nil || !strings.Contains(out, "syntra watch pending") {
			t.Fatalf("harness %s snippet invalid: err=%v out=%q", h, err, out)
		}
	}
}

func TestDetectContextAndResumeCommand(t *testing.T) {
	cases := []struct {
		name        string
		env         map[string]string
		wantHarness string
		wantSession string
		wantSubstr  string
	}{
		{
			name:        "explicit-syntra-env",
			env:         map[string]string{"SYNTRA_HARNESS": "codex", "SYNTRA_SESSION_ID": "override-1", "CLAUDE_SESSION_ID": "cl-99"},
			wantHarness: "codex",
			wantSession: "override-1",
			wantSubstr:  "codex resume override-1",
		},
		{
			name:        "t3-code",
			env:         map[string]string{"T3_THREAD_ID": "t3-abc"},
			wantHarness: "t3-code",
			wantSession: "t3-abc",
			wantSubstr:  "T3 Code thread t3-abc",
		},
		{
			name:        "claude-code",
			env:         map[string]string{"CLAUDE_SESSION_ID": "cl-99"},
			wantHarness: "claude-code",
			wantSession: "cl-99",
			wantSubstr:  "claude --resume cl-99",
		},
		{
			name:        "codex",
			env:         map[string]string{"CODEX_THREAD_ID": "cx-7"},
			wantHarness: "codex",
			wantSession: "cx-7",
			wantSubstr:  "codex resume cx-7",
		},
		{
			name:        "opencode",
			env:         map[string]string{"OPENCODE_SESSION_ID": "oc-3"},
			wantHarness: "opencode",
			wantSession: "oc-3",
			wantSubstr:  "opencode --session oc-3",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := DetectContextFromEnv(func(k string) string { return tc.env[k] }, func() (string, error) { return "/work/app", nil }, "", "", "")
			if ctx.Harness != tc.wantHarness || ctx.SessionID != tc.wantSession {
				t.Fatalf("got %+v, want harness=%s session=%s", ctx, tc.wantHarness, tc.wantSession)
			}
			cmd := ResumeCommand(ctx.Harness, ctx.SessionID, ctx.Cwd, "th-1")
			if !strings.Contains(cmd, tc.wantSubstr) {
				t.Fatalf("ResumeCommand = %q, want substring %q", cmd, tc.wantSubstr)
			}
		})
	}
}
