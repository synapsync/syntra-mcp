package toolclient

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

func milestonePublishRequest() *v1.PublishMilestoneFromToolRequest {
	return &v1.PublishMilestoneFromToolRequest{
		WorkspaceId:      workspaceID,
		ThreadId:         threadID,
		RequestId:        randomUUID(),
		OutboundApproval: "reviewed",
		Definition: &v1.MilestoneDefinition{
			Name:        "Release checklist",
			Description: "Verify before rollout.",
			Mode:        v1.MilestoneMode_MILESTONE_MODE_SEQUENTIAL,
			StepLabels:  []string{"Freeze branch", "Verify health"},
		},
	}
}

func setupMilestoneApp(t *testing.T, milestoneHandler http.Handler, capabilities ...v1.ToolCapability) (*App, *contentFixture) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profile")
	s, err := OpenStore(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	f := &contentFixture{
		threadState: v1.ThreadState_THREAD_STATE_OPEN,
		attempts:    map[string]proto.Message{},
		snapshots:   map[string]*v1.AuthoredContentSnapshot{},
		committed:   make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.Handle(syntrav1connect.NewToolConnectionServiceHandler(f))
	mux.Handle(syntrav1connect.NewAuthoredContentServiceHandler(f))
	mux.Handle(syntrav1connect.NewProjectServiceHandler(f))
	mux.Handle(syntrav1connect.NewProjectTeamServiceHandler(f))
	mux.Handle(syntrav1connect.NewWorkspaceServiceHandler(f))
	mux.Handle(syntrav1connect.NewMessageServiceHandler(f))
	mux.Handle(syntrav1connect.NewThreadServiceHandler(f))
	if milestoneHandler != nil {
		mux.Handle(syntrav1connect.MilestoneServicePublishMilestoneFromToolProcedure, milestoneHandler)
	}
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c, err := NewClient(srv.URL, pool)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config()
	cfg.APIOrigin = srv.URL
	cfg.Capabilities = capabilities
	p, err := NewPending(cfg, accountA)
	if err != nil {
		t.Fatal(err)
	}
	p.State = "active"
	p.ConnectionID = projectID
	now := time.Now().UTC()
	p.CreatedAt = now.Format(time.RFC3339Nano)
	p.ExpiresAt = now.Add(time.Duration(cfg.LifetimeSeconds) * time.Second).Format(time.RFC3339Nano)
	if err = s.Save(p); err != nil {
		t.Fatal(err)
	}
	f.p = p
	app, err := NewApp(context.Background(), c, s)
	if err != nil {
		t.Fatal(err)
	}
	return app, f
}

func TestPublishMilestoneUnsupportedServerDistinctFromPermissionAndKeepsMessagesWorking(t *testing.T) {
	ctx := context.Background()

	// 1. Server without MilestoneService mounted (older server version).
	app, _ := setupMilestoneApp(t, nil,
		v1.ToolCapability_TOOL_CAPABILITY_READ,
		v1.ToolCapability_TOOL_CAPABILITY_PREPARE,
		v1.ToolCapability_TOOL_CAPABILITY_PUBLISH,
		v1.ToolCapability_TOOL_CAPABILITY_PUBLISH_MILESTONE,
	)

	_, err := app.PublishMilestone(ctx, milestonePublishRequest())
	if err == nil {
		t.Fatal("expected unsupported server error when MilestoneService is absent")
	}
	var attemptErr *MilestoneAttemptError
	if !errors.As(err, &attemptErr) {
		t.Fatalf("expected *MilestoneAttemptError, got %T: %v", err, err)
	}
	if attemptErr.Unknown || attemptErr.CanRetry {
		t.Fatalf("unsupported server must be a definite non-retryable error, got %+v", attemptErr)
	}
	unsupportedMsg := err.Error()
	if !strings.Contains(unsupportedMsg, "this Syntra server version does not support milestone publication") {
		t.Fatalf("expected unsupported server diagnostic, got: %s", unsupportedMsg)
	}
	if strings.Contains(strings.ToLower(unsupportedMsg), "permission") || strings.Contains(unsupportedMsg, "Missing capability") {
		t.Fatalf("unsupported server error must be distinct from permission/capability denial: %s", unsupportedMsg)
	}

	// Existing message commands (Prepare, Link, Publish, Messages) remain unaffected on the same older server.
	prep := request()
	s1, err := app.Prepare(ctx, prep, "")
	if err != nil || !proto.Equal(s1.Content, prep.Content) || s1.GetPublishedMessageId() != "" {
		t.Fatalf("Prepare failed against server without milestone endpoint: %v", err)
	}
	x1, err := expectation(s1)
	if err != nil {
		t.Fatal(err)
	}
	linked := proto.CloneOf(s1.Content)
	linked.Destination = &v1.ContentDestination{Target: &v1.ContentDestination_LinkedMemberId{LinkedMemberId: accountB}}
	link := &v1.LinkContentRequest{
		RequestId:     randomUUID(),
		Current:       x1,
		LinkedContent: linked,
	}
	s2, err := app.Link(ctx, link, prep.RequestId)
	if err != nil {
		t.Fatalf("Link failed against server without milestone endpoint: %v", err)
	}
	x2, err := expectation(s2)
	if err != nil {
		t.Fatal(err)
	}
	pub := &v1.PublishContentRequest{
		WorkspaceId:          workspaceID,
		ExpectedAuthorUserId: accountA,
		Current:              x2,
		RequestId:            randomUUID(),
	}
	s3, err := app.Publish(ctx, pub, link.RequestId)
	if err != nil || s3.GetPublishedMessageId() != messageID {
		t.Fatalf("Publish failed against server without milestone endpoint: %v", err)
	}
	if _, err := app.Messages(ctx, workspaceID, threadID, v1.MessageView_MESSAGE_VIEW_PUBLISHED); err != nil {
		t.Fatalf("Messages failed against server without milestone endpoint: %v", err)
	}

	// 2. Server with MilestoneService returning PermissionDenied (distinct from unsupported server).
	var serverErr error
	handler := connect.NewUnaryHandler(
		syntrav1connect.MilestoneServicePublishMilestoneFromToolProcedure,
		func(context.Context, *connect.Request[v1.PublishMilestoneFromToolRequest]) (*connect.Response[v1.PublishMilestoneFromToolResponse], error) {
			return nil, serverErr
		},
	)
	permApp, _ := setupMilestoneApp(t, handler,
		v1.ToolCapability_TOOL_CAPABILITY_READ,
		v1.ToolCapability_TOOL_CAPABILITY_PUBLISH_MILESTONE,
	)

	serverErr = connect.NewError(connect.CodePermissionDenied, errors.New("fixture-private thread role"))
	_, err = permApp.PublishMilestone(ctx, milestonePublishRequest())
	if err == nil {
		t.Fatal("expected permission denied error")
	}
	var permAttemptErr *MilestoneAttemptError
	if !errors.As(err, &permAttemptErr) || permAttemptErr.Unknown || permAttemptErr.CanRetry {
		t.Fatalf("expected definite non-retryable *MilestoneAttemptError, got %+v", err)
	}
	permMsg := err.Error()
	if !strings.Contains(permMsg, "the account does not have permission to publish a milestone in this thread") {
		t.Fatalf("expected permission denied diagnostic, got: %s", permMsg)
	}
	if strings.Contains(permMsg, "server version") || permMsg == unsupportedMsg {
		t.Fatalf("permission denied diagnostic must be distinct from unsupported server: %s", permMsg)
	}

	// 3. Server returning capability denial (also distinct from unsupported server).
	serverErr = actionable.DeniedCapability(milestoneCapability)
	_, err = permApp.PublishMilestone(ctx, milestonePublishRequest())
	if err == nil || !strings.Contains(err.Error(), "Missing capability PUBLISH-MILESTONE") || strings.Contains(err.Error(), "server version") {
		t.Fatalf("expected capability denial distinct from unsupported server, got: %v", err)
	}
}
