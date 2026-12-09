package toolclient

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

const (
	updateMilestoneID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	updateStepID      = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	// 32 bytes of 0xff, base64url without padding.
	updateRevision = "__________________________________________8"
)

type milestoneUpdateServer struct {
	syntrav1connect.UnimplementedMilestoneServiceHandler
	completes []*v1.CompleteMilestoneStepFromToolRequest
	reopens   []*v1.ReopenMilestoneStepFromToolRequest
	failure   error
	list      *v1.ToolThreadMilestones
}

func (s *milestoneUpdateServer) ListMilestonesFromTool(_ context.Context, r *connect.Request[v1.ListMilestonesFromToolRequest]) (*connect.Response[v1.ListMilestonesFromToolResponse], error) {
	return connect.NewResponse(&v1.ListMilestonesFromToolResponse{Projection: s.list}), nil
}

func (s *milestoneUpdateServer) CompleteMilestoneStepFromTool(_ context.Context, r *connect.Request[v1.CompleteMilestoneStepFromToolRequest]) (*connect.Response[v1.CompleteMilestoneStepFromToolResponse], error) {
	s.completes = append(s.completes, proto.CloneOf(r.Msg))
	if s.failure != nil {
		return nil, s.failure
	}
	m := r.Msg
	return connect.NewResponse(&v1.CompleteMilestoneStepFromToolResponse{WorkspaceId: m.WorkspaceId, ThreadId: m.ThreadId, MilestoneId: m.MilestoneId, StepId: m.StepId}), nil
}

func (s *milestoneUpdateServer) ReopenMilestoneStepFromTool(_ context.Context, r *connect.Request[v1.ReopenMilestoneStepFromToolRequest]) (*connect.Response[v1.ReopenMilestoneStepFromToolResponse], error) {
	s.reopens = append(s.reopens, proto.CloneOf(r.Msg))
	if s.failure != nil {
		return nil, s.failure
	}
	m := r.Msg
	return connect.NewResponse(&v1.ReopenMilestoneStepFromToolResponse{WorkspaceId: m.WorkspaceId, ThreadId: m.ThreadId, MilestoneId: m.MilestoneId, StepId: m.StepId}), nil
}

func setupUpdateApp(t *testing.T, server *milestoneUpdateServer, capabilities ...v1.ToolCapability) *App {
	t.Helper()
	if len(capabilities) == 0 {
		capabilities = []v1.ToolCapability{v1.ToolCapability_TOOL_CAPABILITY_READ, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH_MILESTONE}
	}
	app, _ := setupMilestoneMux(t, func(mux *http.ServeMux) { mux.Handle(syntrav1connect.NewMilestoneServiceHandler(server)) }, capabilities...)
	return app
}

func completeRequest(approval string) *v1.CompleteMilestoneStepFromToolRequest {
	return &v1.CompleteMilestoneStepFromToolRequest{
		WorkspaceId: workspaceID, ThreadId: threadID, MilestoneId: updateMilestoneID, StepId: updateStepID,
		RequestId: randomUUID(), ExpectedStepRevision: updateRevision, OutboundApproval: approval,
	}
}

func reopenRequest(approval, reason string) *v1.ReopenMilestoneStepFromToolRequest {
	return &v1.ReopenMilestoneStepFromToolRequest{
		WorkspaceId: workspaceID, ThreadId: threadID, MilestoneId: updateMilestoneID, StepId: updateStepID,
		RequestId: randomUUID(), ExpectedMilestoneRevision: updateRevision, Reason: reason, OutboundApproval: approval,
	}
}

func TestMilestoneStepApprovalAndLocalValidation(t *testing.T) {
	for _, approval := range []string{"", "approved", "REVIEWED"} {
		if err := ValidateCompleteStepRequest(completeRequest(approval)); !errors.Is(err, ErrMilestoneUpdateReview) {
			t.Fatalf("approval %q accepted: %v", approval, err)
		}
	}
	for _, approval := range []string{"reviewed", "skip-review"} {
		if err := ValidateCompleteStepRequest(completeRequest(approval)); err != nil {
			t.Fatalf("approval %s rejected: %v", approval, err)
		}
	}
	if err := ValidateOperationApproval("publish-milestone", "skip-review"); !errors.Is(err, ErrMilestoneReview) {
		t.Fatal("milestone publication must keep requiring reviewed")
	}
	bad := completeRequest("reviewed")
	bad.ExpectedStepRevision = "stale"
	if ValidateCompleteStepRequest(bad) == nil {
		t.Fatal("malformed step revision accepted")
	}
	for _, reason := range []string{"", "   ", strings.Repeat("x", 1001), "bad\x00reason"} {
		if ValidateReopenStepRequest(reopenRequest("reviewed", reason)) == nil {
			t.Fatalf("reason %q accepted", reason)
		}
	}
	if ValidateReopenStepRequest(reopenRequest("reviewed", "Regression found")) != nil {
		t.Fatal("valid reopening rejected")
	}
	unknown := completeRequest("reviewed")
	unknown.ProtoReflect().SetUnknown([]byte{0x78, 0x00})
	if ValidateCompleteStepRequest(unknown) == nil {
		t.Fatal("unknown wire field accepted")
	}
	for _, command := range []string{"complete-milestone-step", "reopen-milestone-step"} {
		if !OutboundApproval(command) {
			t.Fatalf("%s must require outbound approval", command)
		}
	}
}

func TestMilestoneStepSendJournalAndExactRetry(t *testing.T) {
	ctx := context.Background()
	server := &milestoneUpdateServer{failure: connect.NewError(connect.CodeUnavailable, errors.New("down"))}
	app := setupUpdateApp(t, server)
	q := completeRequest("reviewed")
	_, err := app.CompleteMilestoneStep(ctx, q)
	var attempt *MilestoneAttemptError
	if !errors.As(err, &attempt) || !attempt.Unknown || !attempt.CanRetry || !strings.Contains(err.Error(), "milestone update outcome unknown") ||
		!strings.Contains(err.Error(), "Use retry with the same request ID") {
		t.Fatalf("an uncertain failure must expose the retry journal: %v", err)
	}
	// The retained request cannot be changed under the same ID.
	changed := proto.CloneOf(q)
	changed.StepId = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if _, err = app.CompleteMilestoneStep(ctx, changed); err == nil || len(server.completes) != 1 {
		t.Fatalf("a changed request reused the retained ID: %v", err)
	}
	// Retry needs an explicit approval and replays the exact retained request.
	if _, err = app.RetryOutbound(ctx, q.RequestId, "nope"); err == nil {
		t.Fatal("retry accepted an invalid approval")
	}
	server.failure = nil
	out, err := app.RetryOutbound(ctx, q.RequestId, "reviewed")
	if err != nil {
		t.Fatal(err)
	}
	receipt, ok := out.(*MilestoneStepReceipt)
	if !ok || receipt.WorkspaceID != workspaceID || receipt.ThreadID != threadID || receipt.MilestoneID != updateMilestoneID || receipt.StepID != updateStepID {
		t.Fatalf("receipt %+v", out)
	}
	if len(server.completes) != 2 || !proto.Equal(server.completes[0], server.completes[1]) || server.completes[1].OutboundApproval != "reviewed" {
		t.Fatal("retry did not replay the exact retained request")
	}
	// A completed attempt may be retried again: the retained receipt must match.
	if _, err = app.RetryOutbound(ctx, q.RequestId, "skip-review"); err != nil || len(server.completes) != 3 || server.completes[2].OutboundApproval != "reviewed" {
		t.Fatalf("retry changed the retained approval: %v", err)
	}
}

func TestMilestoneStepDefiniteFailuresGiveRefreshGuidance(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		code connect.Code
		text string
	}{
		{connect.CodeAborted, "read it again with milestones"},
		{connect.CodeFailedPrecondition, "read the milestone again"},
		{connect.CodePermissionDenied, "participant or workspace administrator"},
		{connect.CodeUnimplemented, "does not support milestone updates"},
	} {
		server := &milestoneUpdateServer{failure: connect.NewError(test.code, errors.New("secret detail"))}
		app := setupUpdateApp(t, server)
		_, err := app.ReopenMilestoneStep(ctx, reopenRequest("reviewed", "Regression found"))
		var attempt *MilestoneAttemptError
		if !errors.As(err, &attempt) || attempt.Unknown || attempt.CanRetry || !strings.Contains(err.Error(), test.text) || strings.Contains(err.Error(), "secret detail") {
			t.Fatalf("%s: %v", test.code, err)
		}
	}
}

func TestMilestoneStepNeedsCapabilityAndProfile(t *testing.T) {
	server := &milestoneUpdateServer{}
	app := setupUpdateApp(t, server, v1.ToolCapability_TOOL_CAPABILITY_READ)
	if _, err := app.CompleteMilestoneStep(context.Background(), completeRequest("reviewed")); err == nil || len(server.completes) != 0 {
		t.Fatalf("a connection without PUBLISH_MILESTONE reached the server: %v", err)
	}
	if _, err := app.Milestones(context.Background(), workspaceID, threadID); err == nil {
		t.Fatal("milestones read without PUBLISH_MILESTONE")
	}
}

func TestMilestonesReadVerifiesRouting(t *testing.T) {
	ctx := context.Background()
	server := &milestoneUpdateServer{list: &v1.ToolThreadMilestones{WorkspaceId: workspaceID, ThreadId: threadID, CanInteract: true}}
	app := setupUpdateApp(t, server)
	got, err := app.Milestones(ctx, workspaceID, threadID)
	if err != nil || !got.CanInteract {
		t.Fatalf("read failed: %v", err)
	}
	if _, err = app.Milestones(ctx, "not-a-uuid", threadID); err == nil {
		t.Fatal("malformed workspace accepted")
	}
	server.list = &v1.ToolThreadMilestones{WorkspaceId: workspaceID, ThreadId: "dddddddd-dddd-4ddd-8ddd-dddddddddddd"}
	if _, err = app.Milestones(ctx, workspaceID, threadID); err == nil {
		t.Fatal("a response for another thread was accepted")
	}
}
