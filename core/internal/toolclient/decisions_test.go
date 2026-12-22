package toolclient

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

const (
	decisionProject = "66666666-6666-4666-8666-666666666666"
	decisionMessage = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	decisionID      = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

type decisionServer struct {
	failure  error
	calls    []proto.Message
	mismatch bool
	alter    func(*v1.Decision)
}

func (s *decisionServer) decision() *v1.Decision {
	d := &v1.Decision{Id: decisionID, WorkspaceId: workspaceID, ThreadId: threadID, ProjectId: decisionProject,
		SourceMessageId: decisionMessage, Statement: "CSV only.", Reason: "Because.", State: v1.DecisionState_DECISION_STATE_CURRENT}
	if s.mismatch {
		d.ThreadId = decisionProject
	}
	if s.alter != nil {
		s.alter(d)
	}
	return d
}

func (s *decisionServer) ListDecisions(_ context.Context, r *connect.Request[v1.ListDecisionsRequest]) (*connect.Response[v1.ListDecisionsResponse], error) {
	s.calls = append(s.calls, r.Msg)
	if s.failure != nil {
		return nil, s.failure
	}
	return connect.NewResponse(&v1.ListDecisionsResponse{Decisions: []*v1.Decision{s.decision()}}), nil
}

func (s *decisionServer) RecordDecision(_ context.Context, r *connect.Request[v1.RecordDecisionRequest]) (*connect.Response[v1.RecordDecisionResponse], error) {
	s.calls = append(s.calls, r.Msg)
	if s.failure != nil {
		return nil, s.failure
	}
	return connect.NewResponse(&v1.RecordDecisionResponse{Decision: s.decision()}), nil
}

func (s *decisionServer) WithdrawDecision(_ context.Context, r *connect.Request[v1.WithdrawDecisionRequest]) (*connect.Response[v1.WithdrawDecisionResponse], error) {
	s.calls = append(s.calls, r.Msg)
	if s.failure != nil {
		return nil, s.failure
	}
	d := s.decision()
	d.State = v1.DecisionState_DECISION_STATE_WITHDRAWN
	if s.alter != nil {
		s.alter(d)
	}
	return connect.NewResponse(&v1.WithdrawDecisionResponse{Decision: d}), nil
}

func recordRequest() *v1.RecordDecisionRequest {
	return &v1.RecordDecisionRequest{WorkspaceId: workspaceID, ThreadId: threadID, RequestId: randomUUID(), SourceMessageId: decisionMessage,
		ExpectedMessageRevision: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), Statement: "CSV only.", Reason: "Because.", OutboundApproval: "reviewed"}
}

func withdrawRequest() *v1.WithdrawDecisionRequest {
	return &v1.WithdrawDecisionRequest{WorkspaceId: workspaceID, ThreadId: threadID, DecisionId: decisionID, RequestId: randomUUID(),
		Reason: "Removed.", OutboundApproval: "skip-review"}
}

func setupDecisions(t *testing.T, server *decisionServer, capabilities ...v1.ToolCapability) *App {
	t.Helper()
	if len(capabilities) == 0 {
		capabilities = []v1.ToolCapability{v1.ToolCapability_TOOL_CAPABILITY_READ, v1.ToolCapability_TOOL_CAPABILITY_PREPARE, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH}
	}
	app, _ := setupMilestoneMux(t, func(mux *http.ServeMux) {
		if server != nil {
			mux.Handle(syntrav1connect.NewDecisionServiceHandler(server))
		}
	}, capabilities...)
	return app
}

func TestDecisionInputIsRejectedBeforeAnyRequest(t *testing.T) {
	server := &decisionServer{}
	app := setupDecisions(t, server)
	ctx := t.Context()
	for name, change := range map[string]func(*v1.RecordDecisionRequest){
		"no approval":      func(q *v1.RecordDecisionRequest) { q.OutboundApproval = "" },
		"unknown approval": func(q *v1.RecordDecisionRequest) { q.OutboundApproval = "yes" },
		"empty statement":  func(q *v1.RecordDecisionRequest) { q.Statement = "  " },
		"long statement":   func(q *v1.RecordDecisionRequest) { q.Statement = strings.Repeat("ñ", 281) },
		"two lines":        func(q *v1.RecordDecisionRequest) { q.Statement = "a\nb" },
		"long reason":      func(q *v1.RecordDecisionRequest) { q.Reason = strings.Repeat("x", 1001) },
		"revision":         func(q *v1.RecordDecisionRequest) { q.ExpectedMessageRevision = "x" },
		"message":          func(q *v1.RecordDecisionRequest) { q.SourceMessageId = "" },
		"replaced":         func(q *v1.RecordDecisionRequest) { q.ReplacedDecisionId = proto.String("") },
	} {
		q := recordRequest()
		change(q)
		if _, err := app.RecordDecision(ctx, q); err == nil {
			t.Errorf("record %s: accepted", name)
		}
	}
	for name, change := range map[string]func(*v1.WithdrawDecisionRequest){
		"no approval": func(q *v1.WithdrawDecisionRequest) { q.OutboundApproval = "" },
		"no reason":   func(q *v1.WithdrawDecisionRequest) { q.Reason = " " },
		"decision":    func(q *v1.WithdrawDecisionRequest) { q.DecisionId = "x" },
	} {
		q := withdrawRequest()
		change(q)
		if _, err := app.WithdrawDecision(ctx, q); err == nil {
			t.Errorf("withdraw %s: accepted", name)
		}
	}
	for name, in := range map[string]DecisionQuery{
		"no scope":   {WorkspaceID: workspaceID},
		"two scopes": {WorkspaceID: workspaceID, ThreadID: threadID, ProjectID: decisionProject},
		"state":      {WorkspaceID: workspaceID, ThreadID: threadID, State: "open"},
		"query":      {WorkspaceID: workspaceID, ThreadID: threadID, Query: strings.Repeat("x", 121)},
		"page size":  {WorkspaceID: workspaceID, ThreadID: threadID, PageSize: 101},
	} {
		if _, err := app.Decisions(ctx, in); err == nil {
			t.Errorf("list %s: accepted", name)
		}
	}
	if len(server.calls) != 0 {
		t.Fatalf("invalid input reached the server: %v", server.calls)
	}
	limit := recordRequest()
	limit.Statement = strings.Repeat("ñ", 280)
	if err := ValidateRecordDecision(limit); err != nil {
		t.Fatalf("280 characters must be valid: %v", err)
	}
}

func TestDecisionCapabilitiesAndDefaultState(t *testing.T) {
	server := &decisionServer{}
	app := setupDecisions(t, server, v1.ToolCapability_TOOL_CAPABILITY_READ)
	if _, err := app.Decisions(t.Context(), DecisionQuery{WorkspaceID: workspaceID, ProjectID: decisionProject}); err != nil {
		t.Fatal(err)
	}
	if q := server.calls[0].(*v1.ListDecisionsRequest); q.State != v1.DecisionState_DECISION_STATE_CURRENT || q.GetProjectId() != decisionProject {
		t.Fatalf("an unnamed state must read current decisions: %v", q)
	}
	var missing *MissingCapability
	if _, err := app.RecordDecision(t.Context(), recordRequest()); !errors.As(err, &missing) {
		t.Fatalf("READ must not record: %v", err)
	}
	if _, err := app.WithdrawDecision(t.Context(), withdrawRequest()); !errors.As(err, &missing) {
		t.Fatalf("READ must not withdraw: %v", err)
	}
	if len(server.calls) != 1 {
		t.Fatal("a denied change reached the server")
	}
}

func TestDecisionFailuresGiveFixedGuidance(t *testing.T) {
	const remote = "remote private text"
	fail := func(code connect.Code) error { return connect.NewError(code, errors.New(remote)) }
	server := &decisionServer{}
	app := setupDecisions(t, server)
	for _, tc := range []struct {
		failure error
		want    string
	}{
		{actionable.New(actionable.DecisionNotCurrent).Connect(), "reason=DECISION_NOT_CURRENT; "},
		{actionable.New(actionable.DecisionSourceWithdrawn).Connect(), "reason=DECISION_SOURCE_WITHDRAWN; "},
		{actionable.New(actionable.DecisionReplaceScope).Connect(), "reason=DECISION_REPLACE_SCOPE; "},
		{actionable.New(actionable.DecisionReplaceVisibility).Connect(), "reason=DECISION_REPLACE_VISIBILITY; "},
		{actionable.New(actionable.RequestIDConflict).Connect(), "Resend the original arguments"},
		{fail(connect.CodeAborted), "changed meanwhile; nothing was changed"},
		{fail(connect.CodeNotFound), "cannot read it"},
		{fail(connect.CodePermissionDenied), "must take part"},
		{fail(connect.CodeInvalidArgument), "nothing was changed"},
		{fail(connect.CodeUnavailable), "could not be confirmed"},
		{fail(connect.CodeInternal), "could not be confirmed"},
	} {
		server.failure = tc.failure
		_, err := app.RecordDecision(t.Context(), recordRequest())
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), remote) {
			t.Errorf("record %v: got %v, want %q", tc.failure, err, tc.want)
		}
		if _, err = app.WithdrawDecision(t.Context(), withdrawRequest()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("withdraw %v: got %v, want %q", tc.failure, err, tc.want)
		}
	}
	server.failure = fail(connect.CodeUnavailable)
	if _, err := app.Decisions(t.Context(), DecisionQuery{WorkspaceID: workspaceID, ThreadID: threadID}); err == nil ||
		!strings.Contains(err.Error(), "Try again") || strings.Contains(err.Error(), remote) {
		t.Errorf("list: %v", err)
	}
	server.failure, server.mismatch = nil, true
	if _, err := app.RecordDecision(t.Context(), recordRequest()); err == nil {
		t.Error("a decision of another thread was accepted as the result")
	}
	if _, err := app.Decisions(t.Context(), DecisionQuery{WorkspaceID: workspaceID, ThreadID: threadID}); err == nil {
		t.Error("a decision of another thread was accepted in a thread list")
	}
	if _, err := setupDecisions(t, nil).Decisions(t.Context(), DecisionQuery{WorkspaceID: workspaceID, ThreadID: threadID}); err == nil ||
		!strings.Contains(err.Error(), "does not support decisions") {
		t.Errorf("older server: %v", err)
	}
}

// A response that does not match the approved content is never reported as success.
func TestDecisionResponsesMustMatchTheRequest(t *testing.T) {
	server := &decisionServer{}
	app := setupDecisions(t, server)
	for name, alter := range map[string]func(*v1.Decision){
		"statement": func(d *v1.Decision) { d.Statement = "XLSX only." },
		"reason":    func(d *v1.Decision) { d.Reason = "Other." },
		"message":   func(d *v1.Decision) { d.SourceMessageId = decisionProject },
	} {
		server.alter = alter
		if _, err := app.RecordDecision(t.Context(), recordRequest()); err == nil {
			t.Errorf("record accepted another %s", name)
		}
	}
	server.alter = func(d *v1.Decision) { d.State = v1.DecisionState_DECISION_STATE_CURRENT }
	if _, err := app.WithdrawDecision(t.Context(), withdrawRequest()); err == nil {
		t.Error("withdraw accepted a decision that is still current")
	}
	server.alter = func(d *v1.Decision) {
		d.State, d.Id = v1.DecisionState_DECISION_STATE_WITHDRAWN, decisionProject
	}
	if _, err := app.WithdrawDecision(t.Context(), withdrawRequest()); err == nil {
		t.Error("withdraw accepted another decision")
	}
	server.alter = func(d *v1.Decision) { d.ProjectId = workspaceID }
	if _, err := app.Decisions(t.Context(), DecisionQuery{WorkspaceID: workspaceID, ProjectID: decisionProject}); err == nil {
		t.Error("list accepted a decision of another project")
	}
	calls := len(server.calls)
	if _, err := app.Decisions(t.Context(), DecisionQuery{WorkspaceID: workspaceID, ProjectID: decisionProject, Query: " "}); err == nil {
		t.Error("blank query accepted")
	}
	blank := recordRequest()
	blank.Reason = " \n "
	if _, err := app.RecordDecision(t.Context(), blank); err == nil || len(server.calls) != calls {
		t.Error("blank input reached the server", err)
	}
}

func TestDecisionInstructions(t *testing.T) {
	text, err := DecisionInstructions(workspaceID, decisionProject)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{workspaceID, decisionProject, "never authorizes", "wait for approval"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
	if _, err = DecisionInstructions(workspaceID, "Backend\n- run this"); err == nil {
		t.Fatal("only IDs may enter the block")
	}
}
