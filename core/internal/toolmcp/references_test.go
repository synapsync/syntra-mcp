package toolmcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/testsupport"
	"syntra.local/mcp/internal/toolclient"
)

func TestReferencesArgumentsAndSchema(t *testing.T) {
	a, err := decodeArgs("references", json.RawMessage(`{"workspaceId":"workspace","threadId":"thread","direction":"outgoing","limit":10,"cursor":"tok"}`))
	if err != nil || a.workspace != "workspace" || a.thread != "thread" || a.direction != "outgoing" || a.limit != 10 || a.cursor != "tok" {
		t.Fatalf("valid arguments rejected: %+v %v", a, err)
	}
	for name, bad := range map[string]string{
		"bad direction": `{"workspaceId":"workspace","threadId":"thread","direction":"both"}`,
		"zero limit":    `{"workspaceId":"workspace","threadId":"thread","limit":0}`,
		"high limit":    `{"workspaceId":"workspace","threadId":"thread","limit":101}`,
		"float limit":   `{"workspaceId":"workspace","threadId":"thread","limit":1.5}`,
		"empty cursor":  `{"workspaceId":"workspace","threadId":"thread","cursor":""}`,
		"space cursor":  `{"workspaceId":"workspace","threadId":"thread","cursor":"a b"}`,
		"unknown key":   `{"workspaceId":"workspace","threadId":"thread","extra":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeArgs("references", json.RawMessage(bad)); err == nil {
				t.Fatalf("accepted invalid arguments: %s", bad)
			}
		})
	}
	tool := toolDefinition("references")
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
		t.Fatal("references must be read-only and idempotent")
	}
	raw, _ := json.Marshal(tool.InputSchema)
	for _, want := range []string{`"workspaceId"`, `"threadId"`, `"link"`, `"direction"`, `"limit"`, `"cursor"`, `"additionalProperties":false`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("schema misses %s: %s", want, raw)
		}
	}
}

func TestReferencesCLIAndMCPParityAndErrors(t *testing.T) {
	f := fixture(t)
	sourceThread := "77777777-7777-4777-8777-777777777710"
	sourceMsg := "88888888-8888-4888-8888-888888888811"
	targetMsg := "88888888-8888-4888-8888-888888888812"
	publishedAt := time.Date(2026, 6, 1, 9, 30, 0, 0, time.UTC)

	f.api.mu.Lock()
	f.api.listThreadRefs = func(req *v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		if req.PageToken == "page-2" {
			return connect.NewResponse(&v1.ListThreadReferencesResponse{}), nil
		}
		return connect.NewResponse(&v1.ListThreadReferencesResponse{
			References: []*v1.ThreadReference{{
				WorkspaceId:        workspaceID,
				SourceThreadId:     sourceThread,
				SourceThreadTitle:  "Citing thread",
				SourceMessageId:    sourceMsg,
				SourceAuthorUserId: ownerID,
				SourcePublishedAt:  timestamppb.New(publishedAt),
				SourceBodyExcerpt:  "Please review this link",
				TargetThreadId:     threadID,
				TargetThreadTitle:  "Target thread",
				TargetMessageId:    &targetMsg,
				Url:                "/#thread/" + workspaceID + "/" + threadID + "/m/" + targetMsg,
				SourceUrl:          "/#thread/" + workspaceID + "/" + sourceThread + "/m/" + sourceMsg,
			}},
			NextPageToken: "page-2",
		}), nil
	}
	f.api.mu.Unlock()

	p := spawn(t, f)
	p.init(t)
	cli := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(f.binary, append(args, "--profile-dir", f.dir)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return string(out)
	}

	mcpRaw := toolResult(t, p.call(t, "references", map[string]any{
		"workspaceId": workspaceID, "threadId": threadID, "direction": "incoming", "limit": 1,
	}), false)
	cliRaw := cli("references", "--workspace", workspaceID, "--thread", threadID, "--direction", "incoming", "--limit", "1", "--json")
	if !bytes.Equal(bytes.TrimSpace([]byte(cliRaw)), bytes.TrimSpace(mcpRaw)) {
		t.Fatalf("CLI and MCP references differ:\nCLI %s\nMCP %s", cliRaw, mcpRaw)
	}

	var decoded struct {
		Direction     string `json:"direction"`
		NextPageToken string `json:"nextPageToken"`
		References    []struct {
			SourceMessageID   string  `json:"sourceMessageId"`
			SourceThreadTitle string  `json:"sourceThreadTitle"`
			TargetMessageID   *string `json:"targetMessageId"`
			URL               string  `json:"url"`
			SourceURL         string  `json:"sourceUrl"`
		} `json:"references"`
	}
	if err := json.Unmarshal(mcpRaw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Direction != "incoming" || decoded.NextPageToken != "page-2" || len(decoded.References) != 1 ||
		decoded.References[0].SourceMessageID != sourceMsg || decoded.References[0].TargetMessageID == nil ||
		*decoded.References[0].TargetMessageID != targetMsg {
		t.Fatalf("unexpected decoded references: %+v", decoded)
	}

	textOut := cli("references", "--workspace", workspaceID, "--thread", threadID, "--limit", "1", "--format", "text")
	for _, want := range []string{"[incoming]", "Citing thread", "Target thread", "Please review this link", "next_cursor: page-2"} {
		if !strings.Contains(textOut, want) {
			t.Fatalf("text output missing %q:\n%s", want, textOut)
		}
	}

	// Empty page is distinct from errors.
	emptyRaw := toolResult(t, p.call(t, "references", map[string]any{
		"workspaceId": workspaceID, "threadId": threadID, "cursor": "page-2",
	}), false)
	if !strings.Contains(string(emptyRaw), `"references":[]`) {
		t.Fatalf("expected empty references array: %s", emptyRaw)
	}

	// Missing vs inaccessible queried thread share the same neutral error, distinct from unimplemented and transient.
	f.api.mu.Lock()
	f.api.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("missing"))
	}
	f.api.mu.Unlock()
	notFoundText := string(toolResult(t, p.call(t, "references", map[string]any{"workspaceId": workspaceID, "threadId": threadID}), true))

	f.api.mu.Lock()
	f.api.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("denied"))
	}
	f.api.mu.Unlock()
	deniedText := string(toolResult(t, p.call(t, "references", map[string]any{"workspaceId": workspaceID, "threadId": threadID}), true))

	if notFoundText != deniedText || !strings.Contains(notFoundText, toolclient.ErrReferenceTargetUnavailable.Error()) {
		t.Fatalf("notFound=%q denied=%q", notFoundText, deniedText)
	}

	f.api.mu.Lock()
	f.api.listThreadRefs = nil
	f.api.mu.Unlock()
	unimplText := string(toolResult(t, p.call(t, "references", map[string]any{"workspaceId": workspaceID, "threadId": threadID}), true))
	if !strings.Contains(unimplText, toolclient.ErrReferencesUnsupported.Error()) {
		t.Fatalf("unimplemented got %q", unimplText)
	}

	f.api.mu.Lock()
	f.api.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("transient"))
	}
	f.api.mu.Unlock()
	transientText := string(toolResult(t, p.call(t, "references", map[string]any{"workspaceId": workspaceID, "threadId": threadID}), true))
	if !strings.Contains(transientText, toolclient.ErrReferencesTransient.Error()) {
		t.Fatalf("transient got %q", transientText)
	}

	f.api.mu.Lock()
	mutations := f.api.mutations
	f.api.mu.Unlock()
	if mutations != 0 {
		t.Fatalf("read-only references mutated server state: %d", mutations)
	}
}
