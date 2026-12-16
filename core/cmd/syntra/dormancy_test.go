package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

func TestThreadsDormancyOptions(t *testing.T) {
	for _, args := range [][]string{
		{"threads", "--dormancy", ""},
		{"threads", "--dormancy", "paused"},
		{"threads", "--dormancy", "ACTIVE"},
		{"projects", "--dormancy", "active"},
		{"thread", "--dormancy", "dormant"},
		{"messages", "--dormancy", "all"},
	} {
		if err := run(context.Background(), append(args, "--profile-dir", t.TempDir())); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

func TestThreadsTextShowsDormantState(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	rows := []*v1.Thread{
		{Id: "t1", State: v1.ThreadState_THREAD_STATE_OPEN, Title: "Active", LastMessagePublishedAt: timestamppb.New(now.Add(-2 * time.Hour))},
		{Id: "t2", State: v1.ThreadState_THREAD_STATE_OPEN, Dormant: true, Title: "Quiet", LastMessagePublishedAt: timestamppb.New(now.Add(-40 * 24 * time.Hour))},
	}

	t.Setenv("SYNTRA_LOCALE", "en")
	var enOut bytes.Buffer
	if err := writeThreadsText(&enOut, rows, now); err != nil {
		t.Fatal(err)
	}
	enLines := strings.Split(strings.TrimRight(enOut.String(), "\n"), "\n")
	if len(enLines) != 3 || !strings.Contains(enLines[1], "open") || !strings.Contains(enLines[2], "dormant") {
		t.Fatalf("unexpected English output:\n%s", enOut.String())
	}

	t.Setenv("SYNTRA_LOCALE", "es")
	var esOut bytes.Buffer
	if err := writeThreadsText(&esOut, rows, now); err != nil {
		t.Fatal(err)
	}
	esLines := strings.Split(strings.TrimRight(esOut.String(), "\n"), "\n")
	if len(esLines) != 3 || !strings.Contains(esLines[1], "abierto") || !strings.Contains(esLines[2], "en reposo") {
		t.Fatalf("unexpected Spanish output:\n%s", esOut.String())
	}
}
