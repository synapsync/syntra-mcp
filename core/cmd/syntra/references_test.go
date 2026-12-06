package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"syntra.local/mcp/internal/toolclient"
)

func TestReferencesOptionsRejectedBeforeProfile(t *testing.T) {
	ws := "44444444-4444-4444-8444-444444444444"
	th := "77777777-7777-4777-8777-777777777777"
	for _, args := range [][]string{
		{"references"},
		{"references", "--thread", th},
		{"references", "--workspace", ws, "--thread", th, "--direction", "both"},
		{"references", "--workspace", ws, "--thread", th, "--limit", "0"},
		{"references", "--workspace", ws, "--thread", th, "--limit", "101"},
		{"references", "--workspace", ws, "--thread", th, "--format", "xml"},
		{"references", "--workspace", ws, "--thread", th, "--json", "--format", "text"},
		{"references", "--workspace", ws, "--thread", th, "--cursor", "bad cursor"},
	} {
		if err := run(context.Background(), args); err == nil {
			t.Fatalf("expected error for %v", args)
		}
	}
}

func TestWriteReferencesTextSanitizesControlChars(t *testing.T) {
	var out bytes.Buffer
	targetMsg := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	page := &toolclient.ThreadReferencesPage{
		WorkspaceID: "44444444-4444-4444-8444-444444444444",
		ThreadID:    "77777777-7777-4777-8777-777777777777",
		Direction:   "incoming",
		References: []toolclient.ThreadReferenceEntry{{
			WorkspaceID:        "44444444-4444-4444-8444-444444444444",
			SourceThreadID:     "55555555-5555-4555-8555-555555555555",
			SourceThreadTitle:  "Line1\nLine2\x1b[31m",
			SourceMessageID:    "66666666-6666-4666-8666-666666666666",
			SourceAuthorUserID: "11111111-1111-4111-8111-111111111111",
			SourcePublishedAt:  "2026-06-01T00:00:00Z",
			SourceBodyExcerpt:  "Body\r\nExcerpt",
			TargetThreadID:     "77777777-7777-4777-8777-777777777777",
			TargetThreadTitle:  "Target",
			TargetMessageID:    &targetMsg,
			URL:                "https://syntra.example/#thread/44444444-4444-4444-8444-444444444444/77777777-7777-4777-8777-777777777777/m/cccccccc-cccc-4ccc-8ccc-cccccccccccc",
			SourceURL:          "https://syntra.example/#thread/44444444-4444-4444-8444-444444444444/55555555-5555-4555-8555-555555555555/m/66666666-6666-4666-8666-666666666666",
		}},
		NextPageToken: "next-tok",
	}
	if err := writeReferencesText(&out, page); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\r") {
		t.Fatalf("control chars leaked into text output: %q", got)
	}
	for _, want := range []string{"[incoming]", "Line1 Line2 [31m", "Body  Excerpt", "next_cursor: next-tok"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}

	out.Reset()
	empty := &toolclient.ThreadReferencesPage{
		WorkspaceID: page.WorkspaceID,
		ThreadID:    page.ThreadID,
		Direction:   "outgoing",
		References:  []toolclient.ThreadReferenceEntry{},
	}
	if err := writeReferencesText(&out, empty); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No outgoing references for thread") {
		t.Fatalf("unexpected empty output: %q", out.String())
	}
}
