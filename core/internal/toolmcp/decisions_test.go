package toolmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/contentintegrity/actionable"
	"syntra.local/mcp/internal/testsupport"
	"syntra.local/mcp/internal/toolclient"
)

const (
	decisionProjectID = "66666666-6666-4666-8666-666666666666"
	decisionID        = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

type decisionFixture struct {
	mu      sync.Mutex
	calls   []proto.Message
	failure error
}

func (f *decisionFixture) see(m proto.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, m)
	return f.failure
}

func (f *decisionFixture) take() []proto.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func storedDecision(statement, reason string, state v1.DecisionState) *v1.Decision {
	return &v1.Decision{Id: decisionID, WorkspaceId: workspaceID, ThreadId: threadID, ProjectId: decisionProjectID, SourceMessageId: messageID,
		Statement: statement, Reason: reason, State: state, ConfirmedByUserId: ownerID, RecordedThroughAgent: true}
}

func (f *decisionFixture) ListDecisions(_ context.Context, r *connect.Request[v1.ListDecisionsRequest]) (*connect.Response[v1.ListDecisionsResponse], error) {
	if err := f.see(r.Msg); err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListDecisionsResponse{NextPageToken: "next",
		Decisions: []*v1.Decision{storedDecision("CSV only.", "", v1.DecisionState_DECISION_STATE_CURRENT)}}), nil
}

func (f *decisionFixture) RecordDecision(_ context.Context, r *connect.Request[v1.RecordDecisionRequest]) (*connect.Response[v1.RecordDecisionResponse], error) {
	if err := f.see(r.Msg); err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.RecordDecisionResponse{Decision: storedDecision(r.Msg.Statement, r.Msg.Reason, v1.DecisionState_DECISION_STATE_CURRENT)}), nil
}

func (f *decisionFixture) WithdrawDecision(_ context.Context, r *connect.Request[v1.WithdrawDecisionRequest]) (*connect.Response[v1.WithdrawDecisionResponse], error) {
	if err := f.see(r.Msg); err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.WithdrawDecisionResponse{Decision: storedDecision("CSV only.", "", v1.DecisionState_DECISION_STATE_WITHDRAWN)}), nil
}

// Each case drives both real processes and compares the request the server saw and the JSON returned.
func TestDecisionToolsMatchTheCLI(t *testing.T) {
	f := fixture(t)
	service := &decisionFixture{}
	p := spawn(t, f)
	p.init(t)
	cli := func(args ...string) ([]byte, error) {
		cmd := exec.Command(f.binary, append(args, "--profile-dir", f.dir)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		return cmd.CombinedOutput()
	}
	list := map[string]any{"workspaceId": workspaceID, "projectId": decisionProjectID}
	if raw := toolResult(t, p.call(t, "decisions", list), true); !bytes.Contains(raw, []byte("does not support decisions")) {
		t.Fatalf("older server: %s", raw)
	}
	f.api.mu.Lock()
	f.api.decisions = service
	f.api.mu.Unlock()

	requestID := id()
	record := map[string]any{"workspaceId": workspaceID, "threadId": threadID, "sourceMessageId": messageID, "expectedMessageRevision": revision(1),
		"statement": "CSV only.", "reason": strings.Repeat("ñ", 1000), "replacedDecisionId": decisionID, "requestId": requestID, "approval": "reviewed"}
	withdraw := map[string]any{"workspaceId": workspaceID, "threadId": threadID, "decisionId": decisionID, "reason": "Removed.", "requestId": requestID, "approval": "skip-review"}
	for _, tc := range []struct {
		tool  string
		args  map[string]any
		flags []string
	}{
		{"decisions", list, []string{"--workspace", workspaceID, "--project", decisionProjectID}},
		{"decisions", map[string]any{"workspaceId": workspaceID, "threadId": threadID, "state": "all", "query": "csv", "pageSize": 7, "pageToken": "abc"},
			[]string{"--workspace", workspaceID, "--thread", threadID, "--state", "all", "--query", "csv", "--page-size", "7", "--page-token", "abc"}},
		{"record-decision", record, []string{"--workspace", workspaceID, "--thread", threadID, "--message", messageID, "--revision", revision(1),
			"--statement", "CSV only.", "--reason", strings.Repeat("ñ", 1000), "--replaces", decisionID, "--request-id", requestID, "--approval", "reviewed"}},
		{"withdraw-decision", withdraw, []string{"--workspace", workspaceID, "--thread", threadID, "--decision", decisionID, "--reason", "Removed.",
			"--request-id", requestID, "--approval", "skip-review"}},
	} {
		viaMCP := toolResult(t, p.call(t, tc.tool, tc.args), false)
		viaCLI, err := cli(append([]string{tc.tool}, tc.flags...)...)
		// protojson varies its spacing between builds.
		var fromCLI, fromMCP bytes.Buffer
		if err != nil || json.Compact(&fromCLI, viaCLI) != nil || json.Compact(&fromMCP, viaMCP) != nil || !bytes.Equal(fromCLI.Bytes(), fromMCP.Bytes()) {
			t.Fatalf("%s output differs: %v\nCLI %s\nMCP %s", tc.tool, err, viaCLI, viaMCP)
		}
		if calls := service.take(); len(calls) != 2 || !proto.Equal(calls[0], calls[1]) {
			t.Fatalf("%s requests differ: %v", tc.tool, calls)
		}
	}

	for _, approval := range []any{nil, "", "yes"} {
		for tool, args := range map[string]map[string]any{"record-decision": record, "withdraw-decision": withdraw} {
			changed := maps.Clone(args)
			if delete(changed, "approval"); approval != nil {
				changed["approval"] = approval
			}
			if raw := toolResult(t, p.call(t, tool, changed), true); !bytes.Contains(raw, []byte("requires approval reviewed")) {
				t.Fatalf("%s with approval %v: %s", tool, approval, raw)
			}
		}
	}
	if raw, err := cli("withdraw-decision", "--workspace", workspaceID, "--thread", threadID, "--decision", decisionID, "--reason", "Removed.", "--request-id", requestID); err == nil ||
		!bytes.Contains(raw, []byte("requires approval reviewed")) {
		t.Fatalf("CLI without approval: %s", raw)
	}
	if calls := service.take(); len(calls) != 0 {
		t.Fatalf("an unapproved change reached Syntra: %v", calls)
	}

	service.mu.Lock()
	service.failure = actionable.New(actionable.DecisionNotCurrent).Connect()
	service.mu.Unlock()
	viaCLI, err := cli("withdraw-decision", "--workspace", workspaceID, "--thread", threadID, "--decision", decisionID, "--reason", "Removed.", "--request-id", requestID, "--approval", "reviewed")
	viaMCP := toolResult(t, p.call(t, "withdraw-decision", withdraw), true)
	if err == nil || !bytes.Contains(viaMCP, []byte("reason=DECISION_NOT_CURRENT; ")) || !bytes.Contains(viaCLI, viaMCP) {
		t.Fatalf("failure guidance differs:\nCLI %s\nMCP %s", viaCLI, viaMCP)
	}
}

// An unset shell variable must not turn a replacement into a new decision.
func TestDecisionCommandsRejectEmptyFlags(t *testing.T) {
	f := fixture(t)
	service := &decisionFixture{}
	f.api.mu.Lock()
	f.api.decisions = service
	f.api.mu.Unlock()
	record := []string{"record-decision", "--workspace", workspaceID, "--thread", threadID, "--message", messageID, "--revision", revision(1),
		"--statement", "CSV only.", "--request-id", id(), "--approval", "reviewed"}
	list := []string{"decisions", "--workspace", workspaceID, "--thread", threadID}
	for flag, base := range map[string][]string{"--replaces": record, "--reason": record, "--state": list, "--query": list, "--project": list} {
		cmd := exec.Command(f.binary, append(append(slices.Clone(base), flag, ""), "--profile-dir", f.dir)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		if out, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(out, []byte(flag)) {
			t.Errorf("empty %s: %v %s", flag, err, out)
		}
	}
	if calls := service.take(); len(calls) != 0 {
		t.Fatalf("an empty flag reached Syntra: %v", calls)
	}
}

func TestDecisionLinksInBothClients(t *testing.T) {
	f := fixture(t)
	service := &decisionFixture{}
	f.api.mu.Lock()
	f.api.decisions = service
	f.api.mu.Unlock()
	browser := *f.api.p
	browser.Version, browser.Method, browser.BrowserOrigin = 2, "browser", linkOrigin
	browser.Config.ProviderOrigin, browser.Config.PublishableKey = "", ""
	raw, err := json.Marshal(&browser)
	if err != nil || browser.Validate() != nil || os.WriteFile(filepath.Join(f.dir, "profile.json"), raw, 0600) != nil {
		t.Fatal("fixture browser profile")
	}
	p := spawn(t, f)
	p.init(t)
	cli := func(args ...string) ([]byte, error) {
		cmd := exec.Command(f.binary, append(args, "--profile-dir", f.dir)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		return cmd.CombinedOutput()
	}
	threadLink := linkOrigin + "/#thread/" + workspaceID + "/" + threadID
	messageLink := threadLink + "/m/" + messageID
	requestID := id()
	for _, tc := range []struct {
		tool  string
		args  map[string]any
		flags []string
	}{
		{"decisions", map[string]any{"link": threadLink}, []string{"--link", threadLink}},
		{"record-decision", map[string]any{"link": messageLink, "expectedMessageRevision": revision(1), "statement": "CSV only.", "requestId": requestID, "approval": "reviewed"},
			[]string{"--link", messageLink, "--revision", revision(1), "--statement", "CSV only.", "--request-id", requestID, "--approval", "reviewed"}},
		{"withdraw-decision", map[string]any{"link": threadLink, "decisionId": decisionID, "reason": "Removed.", "requestId": requestID, "approval": "reviewed"},
			[]string{"--link", threadLink, "--decision", decisionID, "--reason", "Removed.", "--request-id", requestID, "--approval", "reviewed"}},
	} {
		toolResult(t, p.call(t, tc.tool, tc.args), false)
		if out, err := cli(append([]string{tc.tool}, tc.flags...)...); err != nil {
			t.Fatalf("%s by link: %v %s", tc.tool, err, out)
		}
		if calls := service.take(); len(calls) != 2 || !proto.Equal(calls[0], calls[1]) {
			t.Fatalf("%s requests differ: %v", tc.tool, calls)
		}
	}
	record := map[string]any{"link": threadLink, "expectedMessageRevision": revision(1), "statement": "CSV only.", "requestId": requestID, "approval": "reviewed"}
	if raw := toolResult(t, p.call(t, "record-decision", record), true); !bytes.Contains(raw, []byte(errDecisionLink.Error())) {
		t.Fatalf("MCP thread link: %s", raw)
	}
	if out, err := cli("record-decision", "--link", threadLink, "--revision", revision(1), "--statement", "CSV only.", "--request-id", requestID, "--approval", "reviewed"); err == nil ||
		!bytes.Contains(out, []byte("requires a Syntra message link")) {
		t.Fatalf("CLI thread link: %v %s", err, out)
	}
	if calls := service.take(); len(calls) != 0 {
		t.Fatalf("a thread link recorded something: %v", calls)
	}
}

func TestDecisionInstructionsNeedNoProfile(t *testing.T) {
	f := fixture(t)
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(f.binary, append([]string{"decisions", "instructions"}, args...)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		return cmd.Output()
	}
	want, err := toolclient.DecisionInstructions(workspaceID, decisionProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run("--workspace", workspaceID, "--project", decisionProjectID); err != nil || string(out) != want {
		t.Fatalf("stdout must hold only the block: %v %s", err, out)
	}
	if out, err := run("--project", decisionProjectID); err == nil || len(out) != 0 {
		t.Fatalf("a missing workspace must print nothing: %s", out)
	}
}

func TestDecisionArgumentsAndSchema(t *testing.T) {
	threadLink := linkOrigin + "/#thread/" + workspaceID + "/" + threadID
	messageLink := threadLink + "/m/" + messageID
	record := func(route map[string]any) map[string]any {
		out := map[string]any{"requestId": id(), "expectedMessageRevision": revision(1), "statement": "CSV only.", "approval": "reviewed"}
		maps.Copy(out, route)
		return out
	}
	withdraw := func(route map[string]any) map[string]any {
		out := map[string]any{"requestId": id(), "decisionId": decisionID, "reason": "Removed.", "approval": "reviewed"}
		maps.Copy(out, route)
		return out
	}
	thread := map[string]any{"workspaceId": workspaceID, "threadId": threadID}
	message := map[string]any{"workspaceId": workspaceID, "threadId": threadID, "sourceMessageId": messageID}
	for _, tc := range []struct {
		name, tool, want string
		args             map[string]any
	}{
		{"thread", "decisions", "", thread},
		{"project", "decisions", "", map[string]any{"workspaceId": workspaceID, "projectId": decisionProjectID}},
		{"link", "decisions", "", map[string]any{"link": threadLink}},
		{"no route", "decisions", "workspaceId", map[string]any{}},
		{"no scope", "decisions", "exactly one of threadId and projectId", map[string]any{"workspaceId": workspaceID}},
		{"link and project", "decisions", errMixedLinkRoute.Error(), map[string]any{"link": threadLink, "projectId": decisionProjectID}},
		{"bad state", "decisions", "must be current", map[string]any{"link": threadLink, "state": "open"}},
		{"page size", "decisions", errArguments.Error(), map[string]any{"link": threadLink, "pageSize": 0}},
		{"unknown key", "decisions", errArguments.Error(), map[string]any{"link": threadLink, "approval": "reviewed"}},
		{"IDs", "record-decision", "", record(message)},
		{"message link", "record-decision", "", record(map[string]any{"link": messageLink})},
		{"empty replaced", "record-decision", errArguments.Error(), record(map[string]any{"link": messageLink, "replacedDecisionId": ""})},
		{"no message", "record-decision", errMissingDecisionRoute.Error(), record(thread)},
		{"mixed", "record-decision", errMixedLinkRoute.Error(), record(map[string]any{"link": messageLink, "threadId": threadID})},
		{"IDs", "withdraw-decision", "", withdraw(thread)},
		{"link", "withdraw-decision", "", withdraw(map[string]any{"link": threadLink})},
		{"no thread", "withdraw-decision", errMissingLinkRoute.Error(), withdraw(nil)},
	} {
		raw, _ := json.Marshal(tc.args)
		a, err := decodeArgs(tc.tool, raw)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: %v, want %q", tc.tool, tc.name, err, tc.want)
			continue
		}
		if err != nil {
			continue
		}
		if err = a.resolveLink(t.Context(), tc.tool, nil, toolclient.Profile{Version: 2, BrowserOrigin: linkOrigin}); err != nil {
			t.Fatal(err)
		}
		if a.workspace != workspaceID || (a.project == "" && a.thread != threadID) || (tc.tool == "record-decision" && a.message != messageID) {
			t.Errorf("%s %s: wrong route %+v", tc.tool, tc.name, a)
		}
		var schema jsonschema.Schema
		raw, _ = json.Marshal(toolDefinition(tc.tool).InputSchema)
		if err = json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = resolved.Validate(tc.args); err != nil {
			t.Errorf("%s %s: the schema rejects accepted arguments: %v", tc.tool, tc.name, err)
		}
	}
	a, err := decodeArgs("record-decision", mustJSON(record(map[string]any{"link": threadLink})))
	if err != nil {
		t.Fatal(err)
	}
	if err = a.resolveLink(t.Context(), "record-decision", nil, toolclient.Profile{Version: 2, BrowserOrigin: linkOrigin}); err != errDecisionLink {
		t.Fatalf("a thread link has no source message: %v", err)
	}
	for name, readOnly := range map[string]bool{"decisions": true, "record-decision": false, "withdraw-decision": false} {
		if tool := toolDefinition(name); tool.Annotations.ReadOnlyHint != readOnly || !tool.Annotations.IdempotentHint {
			t.Errorf("%s annotations: %+v", name, tool.Annotations)
		}
	}
}

func mustJSON(v any) []byte { raw, _ := json.Marshal(v); return raw }
