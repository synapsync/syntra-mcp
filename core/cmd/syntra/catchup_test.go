package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

type catchUpReaderFunc func(context.Context, *v1.GetThreadCatchUpRequest) (*v1.GetThreadCatchUpResponse, error)

func (f catchUpReaderFunc) GetThreadCatchUp(ctx context.Context, q *v1.GetThreadCatchUpRequest) (*v1.GetThreadCatchUpResponse, error) {
	return f(ctx, q)
}

func TestShowCatchUp(t *testing.T) {
	const workspace = "44444444-4444-4444-8444-444444444444"
	const thread = "77777777-7777-4777-8777-777777777777"
	const message = "11111111-1111-4111-8111-111111111111"
	const milestone = "22222222-2222-4222-8222-222222222222"
	const branch = "33333333-3333-4333-8333-333333333333"

	brief := &v1.GetThreadCatchUpResponse{
		ThreadId: thread,
		ExpectedFromYou: []*v1.CatchUpExpectedItem{
			{Summary: "Check\nthe draft", Citation: &v1.CatchUpExpectedItem_MessageId{MessageId: message}},
			{Summary: "Review the milestone", Citation: &v1.CatchUpExpectedItem_MilestoneId{MilestoneId: milestone}},
			{Summary: "Follow the branch", Citation: &v1.CatchUpExpectedItem_BranchThreadId{BranchThreadId: branch}},
		},
		Decisions:             []*v1.CatchUpDecision{{Statement: "Ship the fix", SourceMessageId: message}},
		TotalCurrentDecisions: 5,
		Milestones:            []*v1.CatchUpMilestone{{Name: "Release", MilestoneId: milestone, CompletedSteps: 1, TotalSteps: 2, NextStepTitle: "Test"}},
		Branches:              []*v1.CatchUpBranch{{Title: "QA", BranchThreadId: branch, Synthesis: "All tests passed"}},
	}
	since := message
	request := &v1.GetThreadCatchUpRequest{WorkspaceId: workspace, ThreadId: thread, SinceMessageId: &since}
	reader := catchUpReaderFunc(func(_ context.Context, q *v1.GetThreadCatchUpRequest) (*v1.GetThreadCatchUpResponse, error) {
		if q.GetWorkspaceId() != workspace || q.GetThreadId() != thread || q.GetSinceMessageId() != message {
			t.Fatalf("wrong catch-up request: %v", q)
		}
		return brief, nil
	})
	var out bytes.Buffer
	if err := showCatchUp(context.Background(), &out, reader, request, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"What is expected of you",
		"Check the draft [message_id: " + message + "]",
		"Review the milestone [milestone_id: " + milestone + "]",
		"Follow the branch [branch_thread_id: " + branch + "]",
		"Current decisions (5 total)",
		"Ship the fix [message_id: " + message + "]",
		"Active milestones and relevant branches",
		"Release (1/2 steps) [milestone_id: " + milestone + "]",
		"Next step: Test",
		"[branch_thread_id: " + branch + "]\n    Synthesis: All tests passed",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %q", want, out.String())
		}
	}

	out.Reset()
	if err := showCatchUp(context.Background(), &out, reader, request, true); err != nil {
		t.Fatal(err)
	}
	var result v1.GetThreadCatchUpResponse
	if err := protojson.Unmarshal(out.Bytes(), &result); err != nil || !proto.Equal(&result, brief) {
		t.Fatalf("unexpected JSON %q: %v", out.String(), err)
	}
}

func TestCatchUpInformativeOnlyAndReadError(t *testing.T) {
	var out bytes.Buffer
	if err := writeCatchUpText(&out, &v1.GetThreadCatchUpResponse{NothingExpected: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\n  Informative only. Nothing is expected of you.\n") {
		t.Fatalf("missing informative-only line: %q", out.String())
	}

	out.Reset()
	readErr := errors.New("thread unavailable")
	reader := catchUpReaderFunc(func(context.Context, *v1.GetThreadCatchUpRequest) (*v1.GetThreadCatchUpResponse, error) {
		return nil, readErr
	})
	if err := showCatchUp(context.Background(), &out, reader, &v1.GetThreadCatchUpRequest{}, true); !errors.Is(err, readErr) || out.Len() != 0 {
		t.Fatalf("got output %q and error %v", out.String(), err)
	}
}

func TestCatchUpRejectsInvalidOptionsBeforeLoadingProfile(t *testing.T) {
	const workspace = "44444444-4444-4444-8444-444444444444"
	const thread = "77777777-7777-4777-8777-777777777777"
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--workspace", workspace}, "thread_id is required"},
		{[]string{thread}, "workspace_id is required"},
		{[]string{thread, "--workspace", workspace, "--since", ""}, "since_message_id is required"},
		{[]string{"--workspace", workspace, "--since", "invalid", thread}, "since_message_id must be"},
		{[]string{thread, "--workspace", workspace, "--since"}, "option --since"},
		{[]string{thread, "--workspace", workspace, "--approval", "reviewed"}, "option unavailable"},
		{[]string{thread, "--workspace", workspace, thread}, "syntra catch-up THREAD_UUID"},
	} {
		err := run(context.Background(), append([]string{"catch-up"}, test.args...))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%v: got %v, want %q", test.args, err, test.want)
		}
	}
}
