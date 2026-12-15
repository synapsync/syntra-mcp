package main

import (
	"context"
	"strings"
	"testing"
)

func TestCreateBranchCommandOptions(t *testing.T) {
	const w, p, r = "44444444-4444-4444-8444-444444444444", "77777777-7777-4777-8777-777777777777", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	err := run(context.Background(), []string{"create-branch", "--file", "request.json", "--workspace", w, "--thread", p, "--title", "x", "--request-id", r})
	if err == nil || !strings.Contains(err.Error(), "option unavailable for this command: --file") {
		t.Fatalf("a request file must not be accepted: %v", err)
	}
	if err = run(context.Background(), []string{"create-branch", "--workspace", w, "--thread", p, "--request-id", r}); err == nil || !strings.Contains(err.Error(), "--title") {
		t.Fatalf("a title is required: %v", err)
	}
	err = run(context.Background(), []string{"create-branch", "--workspace", w, "--thread", p, "--title", "x", "--request-id", r, "--profile-dir", t.TempDir()})
	if err == nil {
		t.Fatal("without a retained profile the command must fail before any request")
	}
}
