package toolmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

type catchUpFixture func(context.Context, *connect.Request[v1.GetThreadCatchUpRequest]) (*connect.Response[v1.GetThreadCatchUpResponse], error)

func (f catchUpFixture) GetThreadCatchUp(ctx context.Context, req *connect.Request[v1.GetThreadCatchUpRequest]) (*connect.Response[v1.GetThreadCatchUpResponse], error) {
	return f(ctx, req)
}

func TestCatchUpSchema(t *testing.T) {
	tool := toolDefinition("catch_up")
	if !slices.Contains(toolNames, tool.Name) || !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
		t.Fatal("catch_up must be registered as a read-only, idempotent tool")
	}
	schema := tool.InputSchema.(map[string]any)
	props := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || !slices.Equal(schema["required"].([]string), []string{"workspace_id", "thread_id"}) || len(props) != 3 {
		t.Fatalf("unexpected catch_up schema: %v", schema)
	}
	for _, name := range []string{"workspace_id", "thread_id", "since_message_id"} {
		field, ok := props[name].(map[string]any)
		if !ok || field["type"] != "string" || field["minLength"] != 36 || field["maxLength"] != 36 {
			t.Errorf("invalid schema for %s: %v", name, props[name])
		}
	}
}

func TestCatchUpMCPAndCLIAreReadOnly(t *testing.T) {
	const message = "11111111-1111-4111-8111-111111111111"
	const milestone = "22222222-2222-4222-8222-222222222222"
	const branch = "33333333-3333-4333-8333-333333333333"
	const tool = "catch_up"
	f := fixture(t)
	setMilestoneProfile(t, f, connectionID, v1.ToolCapability_TOOL_CAPABILITY_READ)
	brief := &v1.GetThreadCatchUpResponse{
		ThreadId: threadID,
		ExpectedFromYou: []*v1.CatchUpExpectedItem{
			{Summary: "Review", Citation: &v1.CatchUpExpectedItem_MessageId{MessageId: message}},
			{Summary: "Test", Citation: &v1.CatchUpExpectedItem_MilestoneId{MilestoneId: milestone}},
			{Summary: "Follow up", Citation: &v1.CatchUpExpectedItem_BranchThreadId{BranchThreadId: branch}},
		},
		Decisions:             []*v1.CatchUpDecision{{Statement: "Ship the fix", SourceMessageId: message}},
		TotalCurrentDecisions: 8,
		Milestones:            []*v1.CatchUpMilestone{{Name: "Release", MilestoneId: milestone}},
		Branches:              []*v1.CatchUpBranch{{Title: "QA", BranchThreadId: branch}},
	}
	var calls []*v1.GetThreadCatchUpRequest
	f.api.mu.Lock()
	f.api.catchUp = catchUpFixture(func(_ context.Context, r *connect.Request[v1.GetThreadCatchUpRequest]) (*connect.Response[v1.GetThreadCatchUpResponse], error) {
		f.api.mu.Lock()
		defer f.api.mu.Unlock()
		if r.Header().Get("Authorization") != "Bearer "+f.api.p.Secret {
			return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("missing fixture bearer"))
		}
		calls = append(calls, r.Msg)
		return connect.NewResponse(brief), nil
	})
	f.api.mu.Unlock()
	p := spawn(t, f)
	p.init(t)

	route := fmt.Sprintf(`"workspace_id":%q,"thread_id":%q`, workspaceID, threadID)
	duplicate := json.RawMessage(`{` + route + `,"since_message_id":null,"since_message_id":"` + message + `"}`)
	if _, err := decodeArgs(tool, duplicate); err == nil {
		t.Fatal("accepted duplicate since_message_id")
	}
	for _, invalid := range []string{
		`null`, `{}`, `{"thread_id":"invalid","workspace_id":null}`,
		`{` + route + `,"since_message_id":null}`,
		`{` + route + `,"since_message_id":42}`,
		`{` + route + `,"since_message_id":""}`,
		`{` + route + `,"since_message_id":"invalid"}`,
		`{` + route + `,"since_message_id":"00000000-0000-0000-0000-000000000000"}`,
		`{` + route + `,"sinceMessageId":"` + message + `"}`,
	} {
		toolResult(t, p.call(t, tool, json.RawMessage(invalid)), true)
	}
	f.api.mu.Lock()
	if len(calls) != 0 || f.api.identities != 0 {
		t.Errorf("invalid arguments reached the API: %d catch-up requests, %d identity requests", len(calls), f.api.identities)
	}
	f.api.mu.Unlock()

	args := map[string]any{"workspace_id": workspaceID, "thread_id": threadID}
	assertBrief := func(raw []byte) {
		t.Helper()
		var got v1.GetThreadCatchUpResponse
		if err := protojson.Unmarshal(raw, &got); err != nil || !proto.Equal(brief, &got) {
			t.Fatalf("unexpected catch-up output: %s (%v)", raw, err)
		}
	}
	assertBrief(toolResult(t, p.call(t, tool, args), false))
	args["since_message_id"] = message
	reply := p.call(t, tool, args)
	var result struct {
		Structured json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(reply["result"], &result); err != nil || len(result.Structured) == 0 {
		t.Fatalf("catch_up did not return a structured result: %s", reply["result"])
	}
	assertBrief(result.Structured)

	cli, err := milestoneCLI(t, f, nil, "catch-up", threadID, "--workspace", workspaceID, "--since", message, "--json")
	if err != nil {
		t.Fatalf("CLI catch-up failed: %v (%s)", err, cli)
	}
	assertBrief(cli)

	// Exercise the normal tool error when the remote service rejects READ.
	f.api.mu.Lock()
	f.api.catchUp = catchUpFixture(func(context.Context, *connect.Request[v1.GetThreadCatchUpRequest]) (*connect.Response[v1.GetThreadCatchUpResponse], error) {
		return nil, actionable.DeniedCapability(v1.ToolCapability_TOOL_CAPABILITY_READ)
	})
	f.api.mu.Unlock()
	if got := string(toolResult(t, p.call(t, tool, args), true)); !strings.Contains(got, "Missing capability READ") {
		t.Fatalf("unexpected authorization error: %s", got)
	}

	f.api.mu.Lock()
	defer f.api.mu.Unlock()
	if len(calls) != 3 || calls[0].SinceMessageId != nil || calls[1].GetSinceMessageId() != message || calls[2].GetSinceMessageId() != message {
		t.Fatalf("optional message anchor was not forwarded correctly: %v", calls)
	}
	if f.api.mutations != 0 || len(f.api.forks) != 0 || f.api.publishes != 0 {
		t.Fatal("catch-up attempted a workspace write")
	}
}
