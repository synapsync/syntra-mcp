package toolmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/google/jsonschema-go/jsonschema"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/testsupport"
	"syntra.local/mcp/internal/toolclient"
)

const linkOrigin = "https://syntra.example"

func (f *apiFixture) AddThreadParticipant(_ context.Context, r *connect.Request[v1.AddThreadParticipantRequest]) (*connect.Response[v1.AddThreadParticipantResponse], error) {
	q := r.Msg
	if q.WorkspaceId != workspaceID || q.ThreadId != threadID || q.UserId != recipientID {
		return nil, connect.NewError(connect.CodeInvalidArgument, errArguments)
	}
	return connect.NewResponse(&v1.AddThreadParticipantResponse{
		Thread: &v1.Thread{WorkspaceId: workspaceID, Id: threadID}, Added: true,
	}), nil
}

func forbiddenTopLevelKeyword(schema map[string]any) string {
	for _, keyword := range []string{"oneOf", "allOf", "anyOf", "not", "enum", "$ref"} {
		if _, exists := schema[keyword]; exists {
			return keyword
		}
	}
	return ""
}

func checkLinkToolSchema(t *testing.T, name string, schema map[string]any) {
	t.Helper()
	if keyword := forbiddenTopLevelKeyword(schema); keyword != "" {
		t.Errorf("%s has top-level %s", name, keyword)
	}
	if schema["additionalProperties"] != false {
		t.Errorf("%s does not reject unknown top-level properties", name)
	}
}

func TestLinkToolSchemasHaveNoTopLevelCombinators(t *testing.T) {
	for _, name := range toolNames {
		checkLinkToolSchema(t, name, toolDefinition(name).InputSchema.(map[string]any))
	}
	for keyword, raw := range map[string]string{
		"oneOf": `{"oneOf":[{"type":"object"}]}`,
		"allOf": `{"allOf":[{"type":"object"}]}`,
		"anyOf": `{"anyOf":[{"type":"object"}]}`,
		"not":   `{"not":{"type":"string"}}`,
		"enum":  `{"enum":[{}]}`,
		"$ref":  `{"$ref":"#/$defs/route"}`,
	} {
		var schema map[string]any
		if err := json.Unmarshal([]byte(raw), &schema); err != nil {
			t.Fatal(err)
		}
		if got := forbiddenTopLevelKeyword(schema); got != keyword {
			t.Errorf("guard returned %q for a schema with top-level %s", got, keyword)
		}
	}
}

func checkIncompleteLinkRoutes(t *testing.T, call func(*testing.T, string, map[string]any) string) {
	t.Helper()
	for _, name := range []string{"thread", "messages", "ancestry", "references", "add-participant", "fork"} {
		t.Run(name, func(t *testing.T) {
			const generic = "invalid tool arguments"
			want := "provide link, or workspaceId and threadId (never both)"
			base := map[string]any{}
			ids := map[string]any{"workspaceId": workspaceID, "threadId": threadID}
			switch name {
			case "add-participant":
				base["userId"], base["requestId"] = recipientID, id()
			case "fork":
				base["title"], base["requestId"] = "Synthetic untrusted input", id()
				ids = map[string]any{"workspaceId": workspaceID, "sourceThreadId": threadID, "anchorMessageId": messageID}
				want = "provide a message link, or workspaceId, sourceThreadId and anchorMessageId (never both)"
			}
			check := func(label string, fields map[string]any, expected string) {
				t.Run(label, func(t *testing.T) {
					args := maps.Clone(base)
					maps.Copy(args, fields)
					if got := call(t, name, args); got != expected {
						t.Errorf("tool error = %q, want %q", got, expected)
					}
				})
			}
			check("no route", nil, want)
			for key, value := range ids {
				check("only "+key, map[string]any{key: value}, want)
				partial := maps.Clone(ids)
				delete(partial, key)
				check("missing "+key, partial, want)
			}
			for key := range ids {
				for label, value := range map[string]any{"empty": "", "number": 42} {
					invalid := maps.Clone(ids)
					invalid[key] = value
					check(label+" "+key, invalid, want)
				}
			}
			check("empty link", map[string]any{"link": ""}, want)
			check("numeric link", map[string]any{"link": 42}, want)
			check("unknown field with link", map[string]any{"link": "x", "extra": 1}, generic)
			check("unknown field without route", map[string]any{"extra": 1}, generic)
			extra := maps.Clone(ids)
			extra["extra"] = 1
			check("unknown field with IDs", extra, generic)
		})
	}
}

func TestLinkDecodeIncompleteRoutes(t *testing.T) {
	checkIncompleteLinkRoutes(t, func(t *testing.T, name string, args map[string]any) string {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		_, err = decodeArgs(name, raw)
		if err == nil {
			t.Fatal("decoded invalid arguments")
		}
		return err.Error()
	})
}

func TestLinkDecodeRejectsMalformedArgumentObject(t *testing.T) {
	// Duplicate route keys can decode as a map, but the raw object gate
	// must reject them before reporting the missing threadId.
	if _, err := decodeArgs("thread", json.RawMessage(`{"workspaceId":"","workspaceId":null}`)); err != errArguments {
		t.Fatalf("duplicate-key object got %v, want %v", err, errArguments)
	}
}

func TestLinkNullRouteKeepsStrictRejection(t *testing.T) {
	const args = `{"link":null}`
	if _, err := decodeArgs("thread", json.RawMessage(args)); err != errArguments {
		t.Fatalf("null link got %v, want %v", err, errArguments)
	}
	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"thread","arguments":` + args + `}}` + "\n"
	reader := newFrameReader(io.NopCloser(strings.NewReader(line)))
	defer reader.Close()
	if raw, err := io.ReadAll(reader); err == nil || err.Error() != "invalid MCP frame" || len(raw) != 0 {
		t.Fatalf("null route frame returned %d bytes and error %v", len(raw), err)
	}
}

func TestLinkInputSchema(t *testing.T) {
	threadLink := linkOrigin + "/#thread/" + workspaceID + "/" + threadID
	messageLink := threadLink + "/m/" + messageID
	for _, name := range []string{"thread", "messages", "ancestry", "references", "add-participant", "fork", "reply"} {
		t.Run(name, func(t *testing.T) {
			ids := map[string]any{"workspaceId": workspaceID, "threadId": threadID}
			linked := map[string]any{"link": threadLink}
			mixed := map[string]any{"link": threadLink, "workspaceId": workspaceID}
			switch name {
			case "add-participant":
				for _, args := range []map[string]any{ids, linked, mixed} {
					args["userId"], args["requestId"] = recipientID, id()
				}
			case "fork":
				ids = forkArgs(id())
				linked["link"] = messageLink
				for _, args := range []map[string]any{linked, mixed} {
					args["title"], args["requestId"] = "Follow-up", id()
				}
			case "reply":
				ids = map[string]any{"request": map[string]any{"content": map[string]any{"workspaceId": workspaceID, "existingThreadId": threadID}}}
				linked = map[string]any{"link": messageLink, "request": map[string]any{"content": map[string]any{}}}
				mixed = map[string]any{"link": messageLink, "request": map[string]any{"content": map[string]any{"replyToMessageId": messageID}}}
				for _, args := range []map[string]any{ids, linked, mixed} {
					args["approval"] = "reviewed"
				}
			}
			var schema jsonschema.Schema
			raw, _ := json.Marshal(toolDefinition(name).InputSchema)
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			resolved, err := schema.Resolve(nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				args  map[string]any
				valid bool
			}{{ids, true}, {linked, true}, {mixed, false}, {map[string]any{}, false}} {
				raw, _ := json.Marshal(tc.args)
				if err := resolved.Validate(tc.args); tc.valid && err != nil {
					t.Fatalf("schema rejected an accepted route: %v", err)
				}
				a, err := decodeArgs(name, raw)
				if (err == nil) != tc.valid {
					t.Fatalf("argument decode = %v, expected valid=%t", err, tc.valid)
				}
				if err == nil && a.link != "" {
					if err := a.resolveLink(t.Context(), name, nil, toolclient.Profile{Version: 2, BrowserOrigin: linkOrigin}); err != nil {
						t.Fatal(err)
					}
					switch name {
					case "fork":
						if a.fork.WorkspaceId != workspaceID || a.fork.SourceThreadId != threadID || a.fork.AnchorMessageId != messageID {
							t.Fatal("incorrect fork routing")
						}
					case "reply":
						q := a.request.(*v1.PrepareContentRequest).Content
						if q.WorkspaceId != workspaceID || q.GetExistingThreadId() != threadID || q.GetReplyToMessageId() != messageID {
							t.Fatal("missing reply anchor")
						}
					default:
						if a.workspace != workspaceID || a.thread != threadID {
							t.Fatal("incorrect thread routing")
						}
					}
				}
			}
		})
	}
}

func TestLinkProcessParityAndCatalog(t *testing.T) {
	f := fixture(t)
	p := spawn(t, f)
	p.init(t)
	const registered = "identity workspaces projects teams members resolve threads thread messages ancestry references snapshot prepare link publish publish-milestone discard retry add-participant fork reply upload_attachment delete_staged_attachment download_attachment read_attachment_text queue-list queue-take queue-heartbeat queue-release queue-complete"
	if !slices.Equal(toolNames, strings.Fields(registered)) {
		t.Fatal("tool registration order changed")
	}
	p.next++
	p.send(t, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list","params":{}}`, p.next)))
	var catalog struct {
		Tools []struct {
			Name        string
			InputSchema map[string]any `json:"inputSchema"`
		}
	}
	if err := json.Unmarshal(p.receive(t)["result"], &catalog); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range catalog.Tools {
		names = append(names, tool.Name)
		checkLinkToolSchema(t, "tools/list "+tool.Name, tool.InputSchema)
	}
	expected := strings.Fields(registered)
	slices.Sort(expected)
	if !slices.Equal(names, expected) {
		t.Fatalf("tools/list order changed: %v", names)
	}

	cli := func(name string, args ...string) ([]byte, error) {
		cmd := exec.Command(f.binary, append([]string{name, "--profile-dir", f.dir}, args...)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		return cmd.CombinedOutput()
	}
	ids := map[string]any{"workspaceId": workspaceID, "threadId": threadID}
	flags := []string{"--workspace", workspaceID, "--thread", threadID}
	legacy := p.call(t, "thread", ids)
	if raw := toolResult(t, legacy, false); bytes.Contains(raw, []byte(`"link"`)) || bytes.Count(legacy["result"], []byte("reconnect through browser login")) != 1 {
		t.Fatal("expected one MCP v1 notice and no link")
	}
	if raw, err := cli("thread", flags...); err != nil || bytes.Contains(raw, []byte(`"link"`)) || bytes.Count(raw, []byte("reconnect through browser login")) != 1 {
		t.Fatalf("expected one CLI v1 notice and no link: %v", err)
	}
	// Seed the isolated fixture with a valid browser profile shape.
	browser := *f.api.p
	browser.Version, browser.Method, browser.BrowserOrigin = 2, "browser", linkOrigin
	browser.Config.ProviderOrigin, browser.Config.PublishableKey = "", ""
	if err := browser.Validate(); err != nil {
		t.Fatal(err)
	}
	profileJSON, err := json.Marshal(&browser)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "profile.json"), profileJSON, 0600); err != nil {
		t.Fatal(err)
	}
	threadLink := linkOrigin + "/#thread/" + workspaceID + "/" + threadID
	messageLink := threadLink + "/m/" + messageID
	for _, tc := range []struct{ name, input, want string }{
		{"thread", threadLink, threadLink}, {"messages", threadLink, messageLink}, {"threads", "", threadLink},
	} {
		args, cliFlags := ids, flags
		if tc.name == "threads" {
			args, cliFlags = map[string]any{"workspaceId": workspaceID}, []string{"--workspace", workspaceID}
		}
		want := []byte(`"link":"` + tc.want + `"`)
		mcpIDs := toolResult(t, p.call(t, tc.name, args), false)
		cliIDs, err := cli(tc.name, cliFlags...)
		if err != nil || !bytes.Contains(mcpIDs, want) || !bytes.Contains(cliIDs, want) {
			t.Fatalf("%s did not return the expected ID-only link: %v", tc.name, err)
		}
		if tc.input != "" {
			mcpLink := toolResult(t, p.call(t, tc.name, map[string]any{"link": tc.input}), false)
			cliLink, err := cli(tc.name, "--link", tc.input)
			if err != nil || !bytes.Equal(mcpLink, mcpIDs) || !bytes.Equal(cliLink, cliIDs) {
				t.Fatalf("%s changed when routed by link: %v", tc.name, err)
			}
		}
	}
	ownPrepared := toolResult(t, p.call(t, "messages", map[string]any{"link": threadLink, "view": "own-prepared"}), false)
	cliPrepared, err := cli("messages", "--link", threadLink, "--view", "own-prepared")
	if err != nil {
		t.Fatalf("CLI own-prepared read failed: %v", err)
	}
	for _, raw := range [][]byte{ownPrepared, cliPrepared} {
		var data struct {
			PreparedMessages []map[string]json.RawMessage
		}
		if err := json.Unmarshal(raw, &data); err != nil || len(data.PreparedMessages) != 1 {
			t.Fatalf("expected one private preparation: %v", err)
		}
		if _, exists := data.PreparedMessages[0]["link"]; exists {
			t.Fatal("private preparation included a link")
		}
	}

	ancestryLink := linkOrigin + "/#thread/" + workspaceID + "/" + forkReadID
	ancestryIDs := toolResult(t, p.call(t, "ancestry", map[string]any{"workspaceId": workspaceID, "threadId": forkReadID}), false)
	ancestryLinked := toolResult(t, p.call(t, "ancestry", map[string]any{"link": ancestryLink}), false)
	cliAncestry, err := cli("ancestry", "--link", ancestryLink)
	if err != nil || !bytes.Equal(ancestryIDs, ancestryLinked) || !bytes.Equal(bytes.TrimSpace(cliAncestry), ancestryLinked) {
		t.Fatalf("ancestry output changed with linked routing: %v", err)
	}

	const missingMessageID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	for _, tc := range []struct {
		name, command, link, target, view string
		found                             bool
	}{
		{"published", "messages", messageLink, messageID, "", true},
		{"missing", "messages", threadLink + "/m/" + missingMessageID, missingMessageID, "", false},
		{"private preparation", "messages", threadLink + "/m/" + preparedID, preparedID, "own-prepared", false},
		{"thread metadata", "thread", messageLink, messageID, "", false},
		{"inherited", "ancestry", ancestryLink + "/m/" + messageID, messageID, "", true},
		{"empty ancestry", "ancestry", messageLink, messageID, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"link": tc.link}
			flags := []string{"--link", tc.link}
			if tc.view != "" {
				args["view"] = tc.view
				flags = append(flags, "--view", tc.view)
			}
			result := p.call(t, tc.command, args)
			structured := toolResult(t, result, false)
			cliOut, err := cli(tc.command, flags...)
			if err != nil || !bytes.Equal(bytes.TrimSpace(cliOut), structured) {
				t.Fatalf("CLI and MCP link focus differ: %v", err)
			}
			var display struct {
				Content []struct{ Text string }
			}
			if err := json.Unmarshal(result["result"], &display); err != nil || len(display.Content) != 1 || display.Content[0].Text != string(structured) {
				t.Fatal("MCP display differs from structured output")
			}
			type messageRow struct {
				ID, Link string
				Linked   *bool
			}
			var out struct {
				LinkedMessageID    string
				LinkedMessageFound *bool
				Messages           []struct {
					messageRow
					Message messageRow
				}
				PreparedMessages []messageRow
			}
			if err := json.Unmarshal(structured, &out); err != nil || out.LinkedMessageID != tc.target || out.LinkedMessageFound == nil || *out.LinkedMessageFound != tc.found {
				t.Fatalf("incorrect linked message metadata: %s (%v)", structured, err)
			}
			marked := 0
			for _, entry := range out.Messages {
				row := entry.messageRow
				if tc.command == "ancestry" {
					row = entry.Message
				}
				if row.Linked != nil {
					marked++
					if !*row.Linked || row.ID != tc.target || (tc.command == "messages" && row.Link != tc.link) {
						t.Fatalf("wrong message marked: %s", structured)
					}
				}
			}
			for _, row := range out.PreparedMessages {
				if row.Linked != nil {
					t.Fatal("private preparation was marked")
				}
			}
			if (tc.found && marked != 1) || (!tc.found && marked != 0) {
				t.Fatalf("wrong number of marked messages: %s", structured)
			}
		})
	}

	participantRequest := id()
	participant := toolResult(t, p.call(t, "add-participant", map[string]any{
		"link": threadLink, "userId": recipientID, "requestId": participantRequest,
	}), false)
	cliParticipant, err := cli("add-participant", "--link", threadLink, "--member", recipientID, "--request-id", participantRequest)
	var compactCLI, compactMCP bytes.Buffer
	if err != nil || json.Compact(&compactCLI, cliParticipant) != nil || json.Compact(&compactMCP, participant) != nil || !bytes.Equal(compactCLI.Bytes(), compactMCP.Bytes()) {
		t.Fatalf("linked add-participant output differs: %v", err)
	}

	forkRequest := id()
	toolResult(t, p.call(t, "fork", map[string]any{"link": messageLink, "title": "Follow-up", "requestId": forkRequest}), false)
	if _, err := cli("fork", "--link", messageLink, "--title", "Follow-up", "--request-id", forkRequest); err != nil {
		t.Fatalf("linked CLI fork failed: %v", err)
	}

	reply := newRequest()
	reply.Content.WorkspaceId = ""
	reply.Content.Title = "Visible title"
	reply.Content.Destination = &v1.ContentDestination{Target: &v1.ContentDestination_ReplyAll{ReplyAll: true}}
	reply.ExpectedThreadRevision = str(revision(1))
	replyArgs := rpcArgs(t, reply, "")
	replyArgs["link"] = messageLink
	toolResult(t, p.call(t, "reply", replyArgs), false)
	replyCLI := exec.Command(f.binary, "reply", "--approval", "reviewed", "--profile-dir", f.dir, "--link", messageLink, "--context-file", "-")
	replyCLI.Env = testsupport.FixtureCLIEnv()
	replyCLI.Stdin = strings.NewReader("Fixture reply")
	if _, err := replyCLI.CombinedOutput(); err != nil {
		t.Fatalf("linked CLI reply failed: %v", err)
	}
	f.api.mu.Lock()
	forks := slices.Clone(f.api.forks)
	attempts := make([]*v1.PrepareContentRequest, 0, len(f.api.attempts))
	for _, attempt := range f.api.attempts {
		if request, ok := attempt.(*v1.PrepareContentRequest); ok {
			attempts = append(attempts, request)
		}
	}
	f.api.mu.Unlock()
	if len(forks) != 2 || len(attempts) != 2 {
		t.Fatal("expected both clients to call fork and prepare")
	}
	for _, fork := range forks {
		if fork.WorkspaceId != workspaceID || fork.SourceThreadId != threadID || fork.AnchorMessageId != messageID {
			t.Fatal("fork RPC received incorrect routing IDs")
		}
	}
	for _, request := range attempts {
		q := request.Content
		if q.WorkspaceId != workspaceID || q.GetExistingThreadId() != threadID || q.GetReplyToMessageId() != messageID {
			t.Fatal("prepare RPC received incorrect routing IDs")
		}
	}

	count := func() int {
		f.api.mu.Lock()
		defer f.api.mu.Unlock()
		return f.api.identities
	}
	before := count()
	for _, bad := range []string{
		strings.Replace(threadLink, linkOrigin, "https://other.example", 1),
		threadLink + "?access_token=synthetic-private-value",
		threadLink + "/extra", threadLink[:len(threadLink)-1],
		strings.Replace(messageLink, "/#thread/", "/#ticket/", 1),
		strings.Replace(threadLink, "/#", "/?key=value#", 1), "",
	} {
		raw := toolResult(t, p.call(t, "thread", map[string]any{"link": bad}), true)
		if bytes.Contains(raw, []byte("synthetic-private-value")) {
			t.Fatal("MCP echoed the link suffix")
		}
		if raw, err := cli("thread", "--link", bad); err == nil || bytes.Contains(raw, []byte("synthetic-private-value")) {
			t.Fatal("CLI accepted a malformed link or echoed its suffix")
		}
	}
	mixedError := toolResult(t, p.call(t, "thread", map[string]any{"link": threadLink, "workspaceId": workspaceID}), true)
	if string(mixedError) != errMixedLinkRoute.Error() {
		t.Fatal("expected an explicit mixed-route error")
	}
	checkIncompleteLinkRoutes(t, func(t *testing.T, name string, args map[string]any) string {
		return string(toolResult(t, p.call(t, name, args), true))
	})
	toolResult(t, p.call(t, "fork", map[string]any{"link": threadLink, "title": "Follow-up", "requestId": id()}), true)
	if _, err := cli("fork", "--link", threadLink, "--title", "Follow-up", "--request-id", id()); err == nil {
		t.Fatal("CLI fork accepted a link without an anchor")
	}
	if count() != before {
		t.Fatal("rejected routing reached the API")
	}
}

func TestLinkResultHTTPAndBounds(t *testing.T) {
	row := &v1.Thread{WorkspaceId: workspaceID, Id: threadID, Title: "Fixture title"}
	http := toolclient.Profile{Version: 2, BrowserOrigin: "http://syntra.example"}
	out := resultWithLinks(row, false, readOversize, &http, "")
	raw, err := json.Marshal(out)
	if err != nil || out.IsError || len(out.Content) != 2 || bytes.Contains(raw, []byte(`"link"`)) || bytes.Count(raw, []byte("reconnect through browser login")) != 1 {
		t.Fatal("HTTP origin should produce one notice without a link")
	}
	https := toolclient.Profile{Version: 2, BrowserOrigin: linkOrigin}
	row.Title = strings.Repeat("x", MaxResultBytes/2)
	out = resultWithLinks(row, false, readOversize, &https, "")
	if !out.IsError || out.StructuredContent != nil {
		t.Fatal("oversized structured result should fail without partial output")
	}
}
