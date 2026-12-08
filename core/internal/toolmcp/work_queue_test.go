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
		State: v1.WorkQueueState_WORK_QUEUE_STATE_IN_PROGRESS,
	}, nil
}

func (f *apiFixture) ListWorkQueueItems(_ context.Context, r *connect.Request[v1.ListWorkQueueItemsRequest]) (*connect.Response[v1.ListWorkQueueItemsResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.ListWorkQueueItemsResponse{Items: []*v1.WorkQueueItem{item}, NextPageToken: fixtureQueueCursor}), err
}

func (f *apiFixture) TakeWorkQueueItem(_ context.Context, r *connect.Request[v1.TakeWorkQueueItemRequest]) (*connect.Response[v1.TakeWorkQueueItemResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.TakeWorkQueueItemResponse{Item: item, Replayed: true}), err
}

func (f *apiFixture) HeartbeatWorkQueueClaim(_ context.Context, r *connect.Request[v1.HeartbeatWorkQueueClaimRequest]) (*connect.Response[v1.HeartbeatWorkQueueClaimResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.HeartbeatWorkQueueClaimResponse{Item: item}), err
}

func (f *apiFixture) ReleaseWorkQueueClaim(_ context.Context, r *connect.Request[v1.ReleaseWorkQueueClaimRequest]) (*connect.Response[v1.ReleaseWorkQueueClaimResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.ReleaseWorkQueueClaimResponse{Item: item}), err
}

func (f *apiFixture) ProposeWorkQueueOutcome(_ context.Context, r *connect.Request[v1.ProposeWorkQueueOutcomeRequest]) (*connect.Response[v1.ProposeWorkQueueOutcomeResponse], error) {
	item, err := f.recordQueueRequest(r.Msg, r.Header().Get("Authorization"))
	return connect.NewResponse(&v1.ProposeWorkQueueOutcomeResponse{Item: item}), err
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
		{"oldest", "queue-take", map[string]any{"expectedNextItemId": preparedID}, []string{"--expected-next-item-id", preparedID},
			&v1.TakeWorkQueueItemRequest{WorkspaceId: workspaceID, ExpectedNextItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64}},
		{"by ID", "queue-take", map[string]any{"itemId": preparedID}, []string{"--item", preparedID},
			&v1.TakeWorkQueueItemRequest{WorkspaceId: workspaceID, ItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64}},
		{"renew", "queue-heartbeat", map[string]any{"itemId": preparedID}, []string{"--item", preparedID},
			&v1.HeartbeatWorkQueueClaimRequest{WorkspaceId: workspaceID, ItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64}},
		{"release", "queue-release", map[string]any{"itemId": preparedID}, []string{"--item", preparedID},
			&v1.ReleaseWorkQueueClaimRequest{WorkspaceId: workspaceID, ItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64}},
		{"attested", "queue-complete", map[string]any{"itemId": preparedID, "outcome": "consulted", "approval": "reviewed"},
			[]string{"--item", preparedID, "--outcome", "consulted", "--approval", "reviewed"},
			&v1.ProposeWorkQueueOutcomeRequest{WorkspaceId: workspaceID, ItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64,
				Outcome: v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_CONSULTED, OwnerApproved: true}},
		{"pending", "queue-complete", map[string]any{"itemId": preparedID, "outcome": "no_action", "approval": "skip-review"},
			[]string{"--item", preparedID, "--outcome", "no_action", "--approval", "skip-review"},
			&v1.ProposeWorkQueueOutcomeRequest{WorkspaceId: workspaceID, ItemId: preparedID, RequestId: requestID, Revision: math.MaxInt64,
				Outcome: v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_NO_ACTION}},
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
			if bytes.Contains(raw, []byte("contextMarkdown")) || (tc.command == "queue-take" && !bytes.Contains(raw, []byte(`"replayed":true`))) {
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
	if err == nil || len(f.api.queueCalls) != 14 {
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
		{"mixed take routes", "queue-take", map[string]any{"expectedNextItemId": preparedID}},
		{"missing take route", "queue-take", map[string]any{"itemId": nil}},
		{"numeric revision", "queue-take", map[string]any{"revision": 1}},
		{"overflow revision", "queue-heartbeat", map[string]any{"revision": "9223372036854775808"}},
		{"missing approval", "queue-complete", map[string]any{"outcome": "consulted"}},
		{"raw attestation", "queue-complete", map[string]any{"outcome": "consulted", "approval": "reviewed", "ownerApproved": true}},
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
		t.Fatalf("queue-list reconciles claims and retention, so it must not advertise itself as a pure read: %+v", list.Annotations)
	}
	take, ok := toolDefinition("queue-take").InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("unexpected schema type %T", toolDefinition("queue-take").InputSchema)
	}
	if _, combinator := take["oneOf"]; combinator {
		t.Fatal("tool schemas carry no top-level combinators; state the exclusion in the descriptions")
	}
	properties := take["properties"].(map[string]any)
	for _, key := range []string{"itemId", "expectedNextItemId"} {
		if d, _ := properties[key].(map[string]any)["description"].(string); !strings.Contains(d, "exactly one of itemId and expectedNextItemId") {
			t.Fatalf("%s must state the selector exclusion: %q", key, d)
		}
	}
}
