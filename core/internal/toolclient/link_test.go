package toolclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
)

func TestLinkRoundTripAndRejections(t *testing.T) {
	profile := Profile{Version: 2, BrowserOrigin: "https://syntra.example"}
	const ws = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const thread = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const message = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	base := profile.BrowserOrigin + "/#thread/" + ws + "/" + thread
	for _, msg := range []string{"", message} {
		want := base
		if msg != "" {
			want += "/m/" + msg
		}
		raw, err := BuildLink(profile, ws, thread, msg)
		if err != nil || raw != want {
			t.Fatalf("BuildLink = %q, %v", raw, err)
		}
		ids, err := ParseLink(profile, raw)
		if err != nil || ids != (LinkIDs{WorkspaceID: ws, ThreadID: thread, MessageID: msg}) {
			t.Fatalf("ParseLink = %+v, %v", ids, err)
		}
	}
	for name, raw := range map[string]string{
		"foreign":              strings.Replace(base, "syntra.example", "other.example", 1),
		"HTTP":                 strings.Replace(base, "https:", "http:", 1),
		"port":                 strings.Replace(base, "example/", "example:443/", 1),
		"host case":            strings.Replace(base, "syntra.example", "SYNTRA.example", 1),
		"subdomain":            strings.Replace(base, "syntra.example", "web.syntra.example", 1),
		"path":                 strings.Replace(base, "/#", "/app/#", 1),
		"query":                strings.Replace(base, "/#", "/?key=value#", 1),
		"userinfo":             strings.Replace(base, "://", "://user@", 1),
		"trailing slash":       base + "/",
		"suffix":               base + "?access_token=synthetic",
		"extra segment":        base + "/m/" + message + "/extra",
		"uppercase":            strings.Replace(base, ws, strings.ToUpper(ws), 1),
		"nil":                  strings.Replace(base, thread, "00000000-0000-0000-0000-000000000000", 1),
		"short":                base[:len(base)-1],
		"empty fragment":       profile.BrowserOrigin + "/#",
		"retired ticket route": strings.Replace(base, "/#thread/", "/#ticket/", 1),
		"wrong message marker": base + "/x/" + message,
		"encoded":              base + "/m/%63" + message[1:],
		"oversized":            base + strings.Repeat("x", 2<<20),
	} {
		t.Run(name, func(t *testing.T) {
			if ids, err := ParseLink(profile, raw); ids != (LinkIDs{}) || (!errors.Is(err, ErrInvalidLink) && !errors.Is(err, ErrLinkOriginMismatch)) {
				t.Fatalf("expected safe rejection, got %+v, %v", ids, err)
			}
		})
	}
	for _, profile := range []Profile{{Version: 1}, {Version: 2, BrowserOrigin: "http://syntra.example"}, {Version: 2, BrowserOrigin: "https://syntra.example/"}} {
		if link, err := BuildLink(profile, ws, thread, message); link != "" || !errors.Is(err, ErrLinkOriginUnavailable) {
			t.Fatalf("expected unavailable link, got %q, %v", link, err)
		}
		if _, err := ParseLink(profile, base); !errors.Is(err, ErrLinkOriginUnavailable) {
			t.Fatalf("expected unavailable origin, got %v", err)
		}
	}
	if link, err := BuildLink(profile, ws, thread, "private message text"); link != "" || !errors.Is(err, ErrInvalidLink) {
		t.Fatalf("expected invalid message ID, got %q, %v", link, err)
	}
}

func TestAddLinkedMessage(t *testing.T) {
	const target = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	const other = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	const row = `{"id":"` + target + `","contextMarkdown":"<details>café & 東京</details>"}`
	const markedRow = `{"id":"` + target + `","contextMarkdown":"<details>café & 東京</details>","linked":true}`
	const otherRow = `{"id":"` + other + `","replyToMessageId":"` + target + `"}`
	const focus = `"linkedMessageId":"` + target + `","linkedMessageFound":`
	const list = `{"messages":[` + otherRow + "," + row + `],"nextPageToken":"opaque"}`
	for _, tc := range []struct {
		name, raw, messageID, want string
		value                      any
	}{
		{"thread link unchanged", list, "", list, &v1.ListMessagesResponse{}},
		{"published match", list, target, `{` + focus + `true,"messages":[` + otherRow + "," + markedRow + `],"nextPageToken":"opaque"}`, &v1.ListMessagesResponse{}},
		{"missing target", `{"messages":[` + otherRow + `]}`, target, `{` + focus + `false,"messages":[` + otherRow + `]}`, &v1.ListMessagesResponse{}},
		{"empty published result", `{}`, target, `{` + focus + `false}`, &v1.ListMessagesResponse{}},
		{"private preparation", `{"preparedMessages":[` + row + `]}`, target, `{` + focus + `false,"preparedMessages":[` + row + `]}`, &v1.ListMessagesResponse{}},
		{"thread metadata", `{"id":"thread-id","forkedFrom":{"messageId":"` + target + `"}}`, target, `{` + focus + `false,"id":"thread-id","forkedFrom":{"messageId":"` + target + `"}}`, &v1.Thread{}},
		{"inherited match", `{"messages":[{"originThreadId":"source","message":` + row + `}]}`, target, `{` + focus + `true,"messages":[{"originThreadId":"source","message":` + markedRow + `}]}`, &Ancestry{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := AddLinkedMessage(tc.value, []byte(tc.raw), tc.messageID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.messageID == "" && string(raw) != tc.raw {
				t.Fatal("thread link changed the output bytes")
			}
			var got, want map[string]any
			if json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %s, want %s", raw, tc.want)
			}
		})
	}
}

func TestLinkOutputPreservesPublishedMarkdownAndPreparedFields(t *testing.T) {
	const ws = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const thread = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	const message = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	const draft = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	const body = "<details>café & 東京 🦊</details>\n< > & e\u0301"
	profile := Profile{Version: 2, BrowserOrigin: "https://syntra.example"}
	response := &v1.ListMessagesResponse{
		Messages:         []*v1.PublishedMessage{{Id: message, ThreadId: thread, WorkspaceId: ws, ContextMarkdown: body}},
		PreparedMessages: []*v1.PreparedMessage{{Id: draft, ThreadId: thread, WorkspaceId: ws, ContextMarkdown: "Private <draft> & text"}},
		NextPageToken:    "fixture-cursor",
	}
	public, err := MarshalPublicResult(response)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalToolResult(response)
	if err != nil {
		t.Fatal(err)
	}
	out, notice, err := AddResultLinks(profile, response, raw)
	if err != nil || notice != "" {
		t.Fatalf("encoding failed: %v, %q", err, notice)
	}
	if !bytes.Contains(public, []byte("<details>café & 東京 🦊</details>")) ||
		!bytes.Contains(out, []byte("<details>café & 東京 🦊</details>")) {
		t.Fatal("expected the original literal HTML and Unicode in both encodings")
	}
	var original, enriched struct {
		Messages, PreparedMessages []map[string]any
		NextPageToken              string
	}
	if err := json.Unmarshal(public, &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &enriched); err != nil {
		t.Fatal(err)
	}
	if len(enriched.Messages) != 1 || len(enriched.PreparedMessages) != 1 {
		t.Fatal("message lists changed shape")
	}
	published := enriched.Messages[0]
	want := profile.BrowserOrigin + "/#thread/" + ws + "/" + thread + "/m/" + message
	if published["link"] != want || published["contextMarkdown"] != body {
		t.Fatal("published message did not retain its exact body and expected link")
	}
	delete(published, "link")
	if !reflect.DeepEqual(enriched, original) {
		t.Fatal("enrichment changed existing result fields")
	}

	response.Messages = nil
	raw, err = MarshalToolResult(response)
	if err != nil {
		t.Fatal(err)
	}
	out, notice, err = AddResultLinks(profile, response, raw)
	if err != nil || notice != "" || !bytes.Equal(out, raw) {
		t.Fatalf("own-prepared JSON was changed: %v", err)
	}
}

func TestLinkOutputOmitsPendingThreads(t *testing.T) {
	profile := Profile{Version: 2, BrowserOrigin: "https://syntra.example"}
	const ws = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	want := profile.BrowserOrigin + "/#thread/" + ws + "/" + id
	for _, state := range []v1.ThreadState{
		v1.ThreadState_THREAD_STATE_PENDING,
		v1.ThreadState_THREAD_STATE_OPEN,
		v1.ThreadState_THREAD_STATE_CLOSED,
	} {
		t.Run(state.String(), func(t *testing.T) {
			row := &v1.Thread{WorkspaceId: ws, Id: id, State: state}
			for _, msg := range []proto.Message{row, &v1.ListThreadsResponse{Threads: []*v1.Thread{row}}} {
				raw, err := MarshalToolResult(msg)
				if err != nil {
					t.Fatal(err)
				}
				out, _, err := AddResultLinks(profile, msg, raw)
				if err != nil {
					t.Fatal(err)
				}
				if state == v1.ThreadState_THREAD_STATE_PENDING {
					if bytes.Contains(out, []byte(`"link"`)) {
						t.Fatal("pending thread included a link")
					}
				} else if !bytes.Contains(out, []byte(`"link":"`+want+`"`)) {
					t.Fatal("open or closed thread omitted its expected link")
				}
			}
		})
	}
}

func TestParseShortLink(t *testing.T) {
	profile := Profile{Version: 2, BrowserOrigin: "https://syntra.example"}
	ids, err := ParseLink(profile, "https://syntra.example/s/K7M4DR8XQA")
	if err != nil || ids != (LinkIDs{ShortCode: "K7M4DR8XQA"}) {
		t.Fatalf("ParseLink = %+v, %v", ids, err)
	}
	for _, raw := range []string{
		"https://syntra.example/s/K7M4DR8XQ", "https://syntra.example/s/K7M4DR8XQA/", "https://syntra.example/s/K7M4DR8XQA?x=1",
		"https://other.example/s/K7M4DR8XQA", "https://syntra.example/s/k7m4dr8xqa",
	} {
		if ids, err := ParseLink(profile, raw); err == nil || ids != (LinkIDs{}) {
			t.Fatalf("%s accepted: %+v", raw, ids)
		}
	}
}
