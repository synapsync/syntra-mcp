package toolmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/testsupport"
)

const fixtureQueueRevision = "9223372036854775807"
const fixtureQueueCursor = "queue-fixture-cursor"

func (f *apiFixture) recordQueueRequest(q proto.Message, header string) (*v1.WorkQueueItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if header != "Bearer "+f.p.Secret {
		return nil, connect.NewError(connect.CodeUnauthenticated, errArguments)
	}
	f.queueCalls = append(f.queueCalls, q)
	return &v1.WorkQueueItem{
		Id: preparedID, WorkspaceId: workspaceID, SourceThreadId: threadID, SourceMessageId: messageID,
		Instruction: "Owner instruction", Revision: math.MaxInt64,
		State: v1.WorkQueueState_WORK_QUEUE_STATE_DONE, ConfirmedOutcome: v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_CONSULTED,
	}, nil
}

func (f *apiFixture) ListWorkQueueItems(_ context.Context, r *connect.Request[v1.ListWorkQueueItemsRequest]) (*connect.Response[v1.ListWorkQueueItemsResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.ListWorkQueueItemsResponse{Items: []*v1.WorkQueueItem{item}, NextPageToken: fixtureQueueCursor}), err
}

func (f *apiFixture) ConfirmWorkQueueOutcome(_ context.Context, r *connect.Request[v1.ConfirmWorkQueueOutcomeRequest]) (*connect.Response[v1.ConfirmWorkQueueOutcomeResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.ConfirmWorkQueueOutcomeResponse{Item: item, Replayed: true}), err
}

func TestWorkQueueProcessCLIParity(t *testing.T) {
	f := fixture(t)
	setCapabilities := func(caps ...v1.ToolCapability) {
		t.Helper()
		f.api.mu.Lock()
		defer f.api.mu.Unlock()
		profile := *f.api.p
		profile.Version, profile.Method, profile.BrowserOrigin = 2, "browser", linkOrigin
		profile.Config.ProviderOrigin, profile.Config.PublishableKey = "", ""
		profile.Config.Capabilities = caps
		if err := profile.Validate(); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(&profile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, "profile.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		f.api.p = &profile
	}
	setCapabilities(v1.ToolCapability_TOOL_CAPABILITY_READ, v1.ToolCapability_TOOL_CAPABILITY_WORK_QUEUE)
	p := spawn(t, f)
	p.init(t)
	cli := func(name string, args ...string) ([]byte, error) {
		cmd := exec.Command(f.binary, append([]string{name, "--profile-dir", f.dir, "--workspace", workspaceID}, args...)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		return cmd.CombinedOutput()
	}
	requestID := id()
	for _, tc := range []struct {
		name, command string
		fields        map[string]any
		flags         []string
		want          proto.Message
	}{
		{"page", "queue-list", map[string]any{"state": "done", "pageSize": 2, "pageToken": fixtureQueueCursor},
			[]string{"--state", "done", "--page-size", "2", "--page-token", fixtureQueueCursor},
			&v1.ListWorkQueueItemsRequest{WorkspaceId: workspaceID, State: v1.WorkQueueState_WORK_QUEUE_STATE_DONE, PageSize: 2, PageToken: fixtureQueueCursor}},
		{"complete", "queue-complete", map[string]any{"itemId": preparedID, "outcome": "consulted"},
			[]string{"--item", preparedID, "--outcome", "consulted"},
			&v1.ConfirmWorkQueueOutcomeRequest{WorkspaceId: workspaceID, ItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64,
				Outcome: v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_CONSULTED}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fields["workspaceId"] = workspaceID
			if tc.command != "queue-list" {
				tc.fields["requestId"], tc.fields["revision"] = requestID, fixtureQueueRevision
				tc.flags = append(tc.flags, "--request-id", requestID, "--revision", fixtureQueueRevision)
			}
			raw := toolResult(t, p.call(t, tc.command, tc.fields), false)
			out, err := cli(tc.command, tc.flags...)
			if err != nil || !bytes.Equal(bytes.TrimSpace(out), raw) {
				t.Fatalf("CLI and MCP output differ: %v", err)
			}
			link := linkOrigin + "/#thread/" + workspaceID + "/" + threadID + "/m/" + messageID
			for _, required := range []string{link, "Owner instruction", fixtureQueueRevision} {
				if !bytes.Contains(raw, []byte(required)) {
					t.Fatalf("metadata missing %q: %s", required, raw)
				}
			}
			if bytes.Contains(raw, []byte("contextMarkdown")) || (tc.command == "queue-complete" && !bytes.Contains(raw, []byte(`"replayed":true`))) {
				t.Fatalf("unexpected result: %s", raw)
			}
			f.api.mu.Lock()
			defer f.api.mu.Unlock()
			calls := f.api.queueCalls
			if len(calls) < 2 || !proto.Equal(calls[len(calls)-2], tc.want) || !proto.Equal(calls[len(calls)-1], tc.want) {
				t.Fatalf("CLI or MCP did not send the expected %T", tc.want)
			}
		})
	}
	setCapabilities(v1.ToolCapability_TOOL_CAPABILITY_READ, v1.ToolCapability_TOOL_CAPABILITY_MARK_READ)
	raw := toolResult(t, p.call(t, "queue-list", map[string]any{"workspaceId": workspaceID}), true)
	out, err := cli("queue-list")
	for _, diagnostic := range [][]byte{raw, out} {
		if !bytes.Contains(diagnostic, []byte("Missing capability WORK-QUEUE")) || !bytes.Contains(diagnostic, []byte("syntra relogin")) {
			t.Fatalf("queue diagnostic missing: %s", diagnostic)
		}
	}
	f.api.mu.Lock()
	defer f.api.mu.Unlock()
	if err == nil || len(f.api.queueCalls) != 4 {
		t.Fatal("a legacy permission reached the queue RPC")
	}
}

func TestWorkQueueRejectsInvalidToolArguments(t *testing.T) {
	valid, _ := json.Marshal(map[string]any{
		"workspaceId": workspaceID, "itemId": preparedID, "requestId": id(), "revision": fixtureQueueRevision,
	})
	for _, tc := range []struct {
		name, command string
		update        map[string]any
	}{
		{"retired take", "queue-take", nil},
		{"retired heartbeat", "queue-heartbeat", nil},
		{"retired release", "queue-release", nil},
		{"numeric revision", "queue-complete", map[string]any{"revision": 1, "outcome": "consulted"}},
		{"overflow revision", "queue-complete", map[string]any{"revision": "9223372036854775808", "outcome": "consulted"}},
		{"missing outcome", "queue-complete", nil},
		{"legacy approval field", "queue-complete", map[string]any{"outcome": "consulted", "approval": "reviewed"}},
		{"human confirmation", "queue-confirm", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fields map[string]any
			_ = json.Unmarshal(valid, &fields)
			for key, value := range tc.update {
				if value == nil {
					delete(fields, key)
				} else {
					fields[key] = value
				}
			}
			raw, _ := json.Marshal(fields)
			if _, err := decodeArgs(tc.command, raw); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
}

func TestQueueToolMetadataMatchesBehavior(t *testing.T) {
	list := toolDefinition("queue-list")
	if list.Annotations.ReadOnlyHint || list.Annotations.IdempotentHint {
		t.Fatalf("queue-list reconciles retention, so it must not advertise itself as a pure read: %+v", list.Annotations)
	}
	complete, ok := toolDefinition("queue-complete").InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("unexpected schema type %T", toolDefinition("queue-complete").InputSchema)
	}
	properties := complete["properties"].(map[string]any)
	if _, hasApproval := properties["approval"]; hasApproval {
		t.Fatal("queue-complete must not accept legacy approval parameter")
	}
	if !strings.Contains(toolDefinition("queue-complete").Description, "after confirming with the owner") {
		t.Fatalf("unexpected queue-complete description: %q", toolDefinition("queue-complete").Description)
	}
}
