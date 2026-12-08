package toolmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	"syntra.local/mcp/internal/contentintegrity/actionable"
	"syntra.local/mcp/internal/testsupport"
)

func milestoneRequest() *v1.PublishMilestoneFromToolRequest {
	return &v1.PublishMilestoneFromToolRequest{
		WorkspaceId: workspaceID, ThreadId: threadID, RequestId: id(),
		Definition: &v1.MilestoneDefinition{
			Name: "Release e\u0301", Description: "Verify first.\r\nThen publish.",
			Mode:       v1.MilestoneMode_MILESTONE_MODE_FLEXIBLE,
			StepLabels: []string{"  Run checks", "Publish", "Review the result"},
		},
	}
}

func milestoneJSON(t *testing.T, request *v1.PublishMilestoneFromToolRequest) json.RawMessage {
	t.Helper()
	raw, err := protojson.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func milestoneCLI(t *testing.T, f *setup, raw []byte, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), f.binary, append(args, "--profile-dir", f.dir)...)
	cmd.Env = testsupport.FixtureCLIEnv()
	cmd.Stdin = bytes.NewReader(raw)
	return cmd.CombinedOutput()
}

// Add browser-login metadata to the private fixture profile. The test uses
// a different browser origin from the TLS API to catch link origin mix-ups.
func setMilestoneProfile(t *testing.T, f *setup, connection string, capabilities ...v1.ToolCapability) {
	t.Helper()
	f.api.mu.Lock()
	defer f.api.mu.Unlock()
	p := *f.api.p
	p.Version, p.Method, p.BrowserOrigin = 2, "browser", "https://syntra.example.test:8443"
	p.Config.ProviderOrigin, p.Config.PublishableKey = "", ""
	p.Config.Capabilities, p.ConnectionID = capabilities, connection
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(&p)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(f.dir, "profile.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	f.api.p = &p
}

func TestMilestonePublicationAcrossCLIAndMCPRestarts(t *testing.T) {
	f := fixture(t)
	setMilestoneProfile(t, f, connectionID, 1, 6)
	var mu sync.Mutex
	var calls []string
	commits := map[string]*v1.PublishMilestoneFromToolRequest{}
	closed := false
	f.api.mu.Lock()
	f.api.milestone = connect.NewUnaryHandler(syntrav1connect.MilestoneServicePublishMilestoneFromToolProcedure,
		func(_ context.Context, r *connect.Request[v1.PublishMilestoneFromToolRequest]) (*connect.Response[v1.PublishMilestoneFromToolResponse], error) {
			mu.Lock()
			defer mu.Unlock()
			q := r.Msg
			calls = append(calls, q.RequestId)
			if r.Header().Get("Authorization") != "Bearer "+f.api.secret() || q.OutboundApproval != "reviewed" {
				t.Error("missing original credentials or review attestation")
			}
			if old, ok := commits[q.RequestId]; ok {
				if !proto.Equal(old, q) {
					t.Error("retry changed the originally committed request")
				}
				return connect.NewResponse(&v1.PublishMilestoneFromToolResponse{WorkspaceId: q.WorkspaceId, ThreadId: q.ThreadId, MilestoneId: messageID}), nil
			}
			if closed {
				return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("fixture-private closed"))
			}
			commits[q.RequestId] = proto.CloneOf(q)
			panic(http.ErrAbortHandler)
		})
	f.api.mu.Unlock()

	mcp := spawn(t, f)
	mcp.init(t)
	q := milestoneRequest()
	raw := milestoneJSON(t, q)
	args := map[string]any{"request": raw}
	for _, approval := range []string{"", "skip-review"} {
		cliArgs := []string{"publish-milestone", "--file", "-"}
		if approval != "" {
			args["approval"] = approval
			cliArgs = append(cliArgs, "--approval", approval)
		}
		if m := toolResult(t, mcp.call(t, "publish-milestone", args), true); !bytes.Contains(m, []byte("requires approval reviewed")) {
			t.Fatalf("MCP review error: %s", m)
		}
		if out, err := milestoneCLI(t, f, raw, cliArgs...); err == nil || !bytes.Contains(out, []byte("requires approval reviewed")) {
			t.Fatalf("CLI review error: %v %s", err, out)
		}
	}
	for _, extra := range []string{`"pin":false`, `"pin":null`, `"outboundApproval":"reviewed"`, `"requestId":"` + q.RequestId + `"`} {
		bad := append(append([]byte(nil), raw[:len(raw)-1]...), []byte(","+extra+"}")...)
		badArgs := map[string]any{"request": json.RawMessage(bad), "approval": "reviewed"}
		frame, err := json.Marshal(badArgs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = decodeArgs("publish-milestone", frame); err == nil {
			t.Fatalf("MCP accepted forbidden field: %s", extra)
		}
		if out, err := milestoneCLI(t, f, bad, "publish-milestone", "--file", "-", "--approval", "reviewed"); err == nil {
			t.Fatalf("CLI accepted forbidden field: %s", out)
		}
	}
	f.api.mu.Lock()
	identities := f.api.identities
	f.api.mu.Unlock()
	if identities != 0 {
		t.Fatal("a rejected preview crossed the local boundary")
	}

	cliLost, err := milestoneCLI(t, f, raw, "publish-milestone", "--file", "-", "--approval", "reviewed")
	if err == nil || !bytes.Contains(cliLost, []byte("outcome unknown (attempt "+q.RequestId+")")) {
		t.Fatalf("CLI lost response: %v %s", err, cliLost)
	}
	second := milestoneRequest()
	args = map[string]any{"request": milestoneJSON(t, second), "approval": "reviewed"}
	mcpLost := toolResult(t, mcp.call(t, "publish-milestone", args), true)
	if !bytes.Contains(mcpLost, []byte("outcome unknown (attempt "+second.RequestId+")")) {
		t.Fatalf("MCP lost response: %s", mcpLost)
	}
	mu.Lock()
	closed = true
	mu.Unlock()

	changed := proto.CloneOf(q)
	changed.Definition.StepLabels[0] = "A different approved step"
	if out, err := milestoneCLI(t, f, milestoneJSON(t, changed), "publish-milestone", "--file", "-", "--approval", "reviewed"); err == nil || !bytes.Contains(out, []byte("requestId")) {
		t.Fatalf("changed retained request: %v %s", err, out)
	}
	for _, attempt := range []string{q.RequestId, second.RequestId} {
		localFile := filepath.Join(f.dir, "attempt-"+attempt+".json")
		localRecord, err := os.ReadFile(localFile)
		if err != nil || !bytes.Contains(localRecord, []byte(connectionID)) || bytes.Contains(localRecord, []byte(f.api.secret())) {
			t.Fatalf("journal failed private binding: %v", err)
		}
	}

	mcp.in.Close()
	<-mcp.done
	restarted := spawn(t, f)
	restarted.init(t)
	retryArgs := map[string]any{"requestId": q.RequestId, "approval": "skip-review"}
	rawError := toolResult(t, restarted.call(t, "retry", retryArgs), true)
	if !bytes.Contains(rawError, []byte("requires approval reviewed")) {
		t.Fatalf("retry review error: %s", rawError)
	}
	retryArgs["approval"] = "reviewed"
	replayed := toolResult(t, restarted.call(t, "retry", retryArgs), false)
	wantLink := "https://syntra.example.test:8443/?milestone=" + workspaceID + "/" + threadID + "/" + messageID + "#thread/" + workspaceID + "/" + threadID
	assertReceipt := func(raw []byte) {
		t.Helper()
		var fields map[string]string
		if json.Unmarshal(raw, &fields) != nil || len(fields) != 4 || fields["workspaceId"] != workspaceID ||
			fields["threadId"] != threadID || fields["milestoneId"] != messageID || fields["link"] != wantLink {
			t.Fatalf("unexpected receipt: %s", raw)
		}
	}
	assertReceipt(replayed)
	cliReplay, err := milestoneCLI(t, f, nil, "retry", "--request", second.RequestId, "--approval", "reviewed")
	if err != nil {
		t.Fatalf("CLI retry failed: %v %s", err, cliReplay)
	}
	assertReceipt(cliReplay)
	mu.Lock()
	if len(commits) != 2 || !slices.Equal(calls, []string{q.RequestId, second.RequestId, q.RequestId, second.RequestId}) {
		t.Error("unexpected writes or retry calls")
	}
	mu.Unlock()

	f.api.mu.Lock()
	f.api.forbidden = true
	f.api.mu.Unlock()
	revoked := toolResult(t, restarted.call(t, "retry", retryArgs), true)
	if !bytes.Contains(revoked, []byte("outcome unknown (attempt "+q.RequestId+")")) || !bytes.Contains(revoked, []byte("Check the thread")) {
		t.Fatalf("revoked retry was not reported as unknown: %s", revoked)
	}
	f.api.mu.Lock()
	f.api.forbidden = false
	f.api.mu.Unlock()
	setMilestoneProfile(t, f, id(), 1, 6)
	replaced, err := milestoneCLI(t, f, nil, "retry", "--request", second.RequestId, "--approval", "reviewed")
	if err == nil || !bytes.Contains(replaced, []byte("the original profile and connection are required")) || !bytes.Contains(replaced, []byte(second.RequestId)) {
		t.Fatalf("replacement connection retry: %v %s", err, replaced)
	}
	if out, err := milestoneCLI(t, f, nil, "forget"); err != nil {
		t.Fatalf("forget fixture profile: %v %s", err, out)
	}
	removed := toolResult(t, restarted.call(t, "retry", retryArgs), true)
	if !bytes.Contains(removed, []byte("outcome unknown (attempt "+q.RequestId+")")) || !bytes.Contains(removed, []byte("Check the thread")) {
		t.Fatalf("missing original profile was not reported as unknown: %s", removed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 4 {
		t.Fatal("a blocked retry reached the write endpoint")
	}
}

func TestMilestoneUnsupportedServerAndPermissionDiagnostics(t *testing.T) {
	f := fixture(t)
	mcp := spawn(t, f)
	mcp.init(t)
	check := func(want string) {
		t.Helper()
		q := milestoneRequest()
		raw := milestoneJSON(t, q)
		result := toolResult(t, mcp.call(t, "publish-milestone", map[string]any{"request": raw, "approval": "reviewed"}), true)
		cli, err := milestoneCLI(t, f, raw, "publish-milestone", "--file", "-", "--approval", "reviewed")
		if err == nil || !bytes.Contains(result, []byte(want)) || !bytes.Contains(cli, []byte(want)) {
			t.Fatalf("expected %q, CLI %v %s, MCP %s", want, err, cli, result)
		}
	}
	check("Missing capability PUBLISH-MILESTONE")
	setMilestoneProfile(t, f, connectionID, 1, 2, 3, 6)
	check("server version does not support milestone publication")

	// Against the same server without the milestone endpoint, existing message commands remain unaffected.
	msgReq := newRequest()
	msgRaw, err := protojson.Marshal(msgReq)
	if err != nil {
		t.Fatal(err)
	}
	mcpPrep := toolResult(t, mcp.call(t, "prepare", map[string]any{"request": json.RawMessage(msgRaw), "approval": "skip-review"}), false)
	if !bytes.Contains(mcpPrep, []byte(preparedID)) {
		t.Fatalf("MCP prepare failed against server without milestone endpoint: %s", mcpPrep)
	}
	cliReq := newRequest()
	cliRaw, err := protojson.Marshal(cliReq)
	if err != nil {
		t.Fatal(err)
	}
	cliPrep, err := milestoneCLI(t, f, cliRaw, "prepare", "--file", "-", "--approval", "skip-review")
	if err != nil || !bytes.Contains(cliPrep, []byte(preparedID)) {
		t.Fatalf("CLI prepare failed against server without milestone endpoint: %v %s", err, cliPrep)
	}
	denial := func(err error) {
		f.api.mu.Lock()
		defer f.api.mu.Unlock()
		f.api.milestone = connect.NewUnaryHandler(syntrav1connect.MilestoneServicePublishMilestoneFromToolProcedure,
			func(context.Context, *connect.Request[v1.PublishMilestoneFromToolRequest]) (*connect.Response[v1.PublishMilestoneFromToolResponse], error) {
				return nil, err
			})
	}
	denial(actionable.DeniedCapability(v1.ToolCapability_TOOL_CAPABILITY_PUBLISH_MILESTONE))
	check("Missing capability PUBLISH-MILESTONE")
	denial(connect.NewError(connect.CodePermissionDenied, errors.New("fixture-private thread role")))
	check("the account does not have permission to publish a milestone in this thread")

	setMilestoneProfile(t, f, connectionID, 1, 2, 3)
	out, err := milestoneCLI(t, f, nil, "login", "--publish-milestone")
	if err == nil || !strings.Contains(string(out), "syntra relogin") {
		t.Fatalf("milestone grant cannot be added silently: %v %s", err, out)
	}
}
