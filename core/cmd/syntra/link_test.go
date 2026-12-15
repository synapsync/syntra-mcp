package main

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
)

func TestLinkCommandRejectsMixedOptionsBeforeProfile(t *testing.T) {
	for _, name := range []string{"thread", "messages", "ancestry", "branches", "references", "add-participant", "create-branch", "fork", "reply"} {
		for _, option := range []string{"--workspace", "--thread"} {
			assertForkOptionError(t, []string{name, "--link=synthetic", option + "="}, "mutually exclusive")
		}
	}
	for _, name := range []string{"fork", "reply"} {
		assertForkOptionError(t, []string{name, "--link=synthetic", "--message="}, "mutually exclusive")
	}
	if err := run(context.Background(), []string{"threads", "--link=synthetic"}); err == nil || !strings.Contains(err.Error(), "option unavailable") {
		t.Fatal("threads accepted --link")
	}
}

func TestLinkResultPreservesPublicFields(t *testing.T) {
	const workspace = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const thread = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const message = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	const origin = "https://syntra.example"
	base := origin + "/#thread/" + workspace + "/" + thread
	row := &v1.Thread{Id: thread, WorkspaceId: workspace, Title: "Private title", MessageCount: 9007199254740993}
	for _, tc := range []struct {
		output proto.Message
		want   string
	}{
		{row, base},
		{&v1.ListThreadsResponse{Threads: []*v1.Thread{row}}, base},
		{&v1.ListMessagesResponse{Messages: []*v1.PublishedMessage{{Id: message, ThreadId: thread, WorkspaceId: workspace, ContextMarkdown: "Private message text"}}}, base + "/m/" + message},
	} {
		raw, err := toolclient.MarshalToolResult(tc.output)
		if err != nil {
			t.Fatal(err)
		}
		for _, profile := range []toolclient.Profile{{Version: 1}, {Version: 2, BrowserOrigin: "http://syntra.example"}} {
			out, notice, err := toolclient.AddResultLinks(profile, tc.output, raw)
			if err != nil || notice != toolclient.ErrLinkOriginUnavailable.Error() || string(out) != string(raw) {
				t.Fatal("a profile without an HTTPS browser origin changed the JSON")
			}
		}
		profile := toolclient.Profile{Version: 2, BrowserOrigin: origin, Secret: "synthetic private bearer"}
		out, notice, err := toolclient.AddResultLinks(profile, tc.output, raw)
		if err != nil || notice != "" || !strings.Contains(string(out), `"link":"`+tc.want+`"`) {
			t.Fatal("expected a link consisting only of the origin and routing IDs")
		}
		if _, err = toolclient.ParseLink(profile, tc.want); err != nil {
			t.Fatal(err)
		}
		if tc.output == row && !strings.Contains(string(out), `"messageCount":"9007199254740993"`) {
			t.Fatal("message count lost its original encoding")
		}
	}
}
