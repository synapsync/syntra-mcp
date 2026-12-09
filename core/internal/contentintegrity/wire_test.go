package contentintegrity

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
)

const owner = "11111111-1111-4111-8111-111111111111"
const workspace = "22222222-2222-4222-8222-222222222222"
const thread = "33333333-3333-4333-8333-333333333333"
const anchor = "44444444-4444-4444-8444-444444444444"
const request = "55555555-5555-4555-8555-555555555555"
const member = "66666666-6666-4666-8666-666666666666"

func revision() string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)) }
func wireContent() *v1.AuthoredContent {
	return &v1.AuthoredContent{FormatVersion: CurrentFormat, ExpectedAuthorUserId: owner, WorkspaceId: workspace, Title: "  Subject\r\n", OriginalDestinationIntent: "Pedró", Destination: &v1.ContentDestination{Target: &v1.ContentDestination_LinkedMemberId{LinkedMemberId: member}}, ContextMarkdown: " plain text\t"}
}
func contentDigest(t *testing.T, c *v1.AuthoredContent) []byte {
	t.Helper()
	local, e := FromProto(c)
	if e != nil {
		t.Fatal(e)
	}
	d, e := Digest(local)
	if e != nil {
		t.Fatal(e)
	}
	return d[:]
}
func send(t *testing.T) *v1.SendContentRequest {
	c := wireContent()
	return &v1.SendContentRequest{Content: c, ExpectedContentDigest: contentDigest(t, c), RequestId: request}
}
func TestSendIntegrityAndModes(t *testing.T) {
	r := send(t)
	if e := ValidateSend(r, owner); e != nil {
		t.Fatal(e)
	}
	for name, change := range map[string]func(*v1.SendContentRequest){
		"missing digest": func(r *v1.SendContentRequest) { r.ExpectedContentDigest = nil }, "tampered bytes": func(r *v1.SendContentRequest) { r.Content.ContextMarkdown += " " }, "missing author": func(r *v1.SendContentRequest) { r.Content.ExpectedAuthorUserId = "" }, "bad revision": func(r *v1.SendContentRequest) { r.ExpectedThreadRevision = proto.String("bad") }, "revision on new thread": func(r *v1.SendContentRequest) { r.ExpectedThreadRevision = proto.String(revision()) }, "bad request id": func(r *v1.SendContentRequest) { r.RequestId = "x" }, "unknown": func(r *v1.SendContentRequest) { r.ProtoReflect().SetUnknown([]byte{0x98, 6, 1}) }, "empty provenance": func(r *v1.SendContentRequest) {
			r.ClientReported = &v1.ClientReportedProvenance{Model: proto.String("")}
		}, "blank body": func(r *v1.SendContentRequest) {
			r.Content.ContextMarkdown = " \t\n"
			r.ExpectedContentDigest = contentDigest2(r.Content)
		}, "message title": func(r *v1.SendContentRequest) {
			r.Content.Summary = "a message title"
			r.ExpectedContentDigest = contentDigest2(r.Content)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := proto.Clone(r).(*v1.SendContentRequest)
			change(c)
			if ValidateSend(c, owner) == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	if ValidateSend(r, member) == nil {
		t.Fatal("wrong owner accepted")
	}
	reply := send(t)
	reply.Content.ExistingThreadId = proto.String(thread)
	reply.ExpectedContentDigest = contentDigest(t, reply.Content)
	if ValidateSend(reply, owner) == nil {
		t.Fatal("reply without the expected thread revision")
	}
	reply.ExpectedThreadRevision = proto.String(revision())
	if e := ValidateSend(reply, owner); e != nil {
		t.Fatal(e)
	}
}

// contentDigest2 is the digest without a testing.T, used while a case mutates its content; an
// invalid content yields a nil digest, which the validator rejects too.
func contentDigest2(c *v1.AuthoredContent) []byte {
	local, e := FromProto(c)
	if e != nil {
		return nil
	}
	d, e := Digest(local)
	if e != nil {
		return nil
	}
	return d[:]
}

func TestDestinationIsDeliverableOnlyWhenLinked(t *testing.T) {
	c := wireContent()
	if !LinkedDestination(c.Destination) {
		t.Fatal("a linked member is deliverable")
	}
	c.Destination = &v1.ContentDestination{Target: &v1.ContentDestination_UnlinkedLabel{UnlinkedLabel: "Pedró"}}
	if LinkedDestination(c.Destination) {
		t.Fatal("an unlinked label must not be deliverable")
	}
	// The destination is part of the digest: changing it requires a fresh exact request.
	linked := wireContent()
	if bytes.Equal(contentDigest(t, c), contentDigest(t, linked)) {
		t.Fatal("destination is not bound by the digest")
	}
	r := send(t)
	r.Content.Destination = c.Destination
	if ValidateSend(r, owner) == nil {
		t.Fatal("destination swapped under an old digest")
	}
}
func TestDomainBytePolicy(t *testing.T) {
	c := wireContent()
	// Legacy v1 content keeps its summary byte-exact.
	c.FormatVersion, c.Summary = 1, " \t\r\n"
	c.ContextMarkdown = "\x01\x7f"
	if _, e := FromProto(c); e != nil {
		t.Fatal("non-NUL controls/whitespace must remain exact", e)
	}
	c.Summary = "NUL\x00"
	if _, e := FromProto(c); e == nil {
		t.Fatal("PostgreSQL NUL accepted")
	}
	c = wireContent()
	c.ContextMarkdown = "NUL\x00"
	if _, e := FromProto(c); e == nil {
		t.Fatal("PostgreSQL NUL accepted in a current body")
	}
	c = wireContent()
	c.Destination.ProtoReflect().SetUnknown([]byte{0x98, 6, 1})
	if _, e := FromProto(c); e == nil {
		t.Fatal("nested unknown accepted")
	}
}
func TestProvenanceBytePolicy(t *testing.T) {
	for _, field := range []string{"provider", "model", "tool", "run"} {
		for _, text := range []string{"\x00", "bad\x00suffix", "", strings.Repeat("é", 129), string([]byte{0xff})} {
			p := &v1.ClientReportedProvenance{}
			switch field {
			case "provider":
				p.Provider = &text
			case "model":
				p.Model = &text
			case "tool":
				p.Tool = &text
			case "run":
				p.Run = &text
			}
			r := send(t)
			r.ClientReported = p
			if ValidateSend(r, owner) == nil {
				t.Fatal("invalid reported context accepted", field)
			}
		}
	}
	accepted := " \t\r\n\x01é"
	r := send(t)
	r.ClientReported = &v1.ClientReportedProvenance{Model: &accepted}
	if e := ValidateSend(r, owner); e != nil {
		t.Fatal(e)
	}
}
func TestStrictJSONPresenceGate(t *testing.T) {
	r := send(t)
	raw, e := protojson.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	target := &v1.SendContentRequest{}
	if e = DecodeStrictJSON(raw, target); e != nil {
		t.Fatal(e)
	}
	if !proto.Equal(r, target) {
		t.Fatal("JSON changed content")
	}
	// Decoder normally treats null as absent, so every variant is tested raw.
	for _, inactive := range []string{`""`, `null`, `"Carlos"`} {
		bad := strings.Replace(string(raw), `"linkedMemberId":"`+member+`"`, `"linkedMemberId":"`+member+`","unlinkedLabel":`+inactive, 1)
		if bad == string(raw) {
			t.Fatal("fixture replacement missed")
		}
		if DecodeStrictJSON([]byte(bad), target) == nil {
			t.Fatalf("inactive variant accepted: %s", inactive)
		}
	}
	for _, bad := range []string{`{"content":null}`, `{"content":{},"content":{}}`, `{"expectedContentDigest":"AA==","expectedContentDigest":"AA=="}`, `{"unexpected":1}`, `{"content":{"summary":"\ud800"}}`, `{"content":{"summary":"\udc00"}}`, `{"content":{"summary":"\ud800x"}}`, `{"content":{"existingThreadId":null}}`, `{"content":{"projectId":null}}`, `{"content":{"destination":{"unlinkedLabel":"Pedro","unlinkedLabel":"Pedro"}}}`} {
		before := proto.Clone(target)
		if DecodeStrictJSON([]byte(bad), target) == nil {
			t.Fatalf("bad JSON accepted: %s", bad)
		}
		if !proto.Equal(before, target) {
			t.Fatal("failed decode mutated target")
		}
	}
	if DecodeStrictJSON([]byte("{\"content\":{\"summary\":\"\xff\"}}"), target) == nil {
		t.Fatal("invalid raw UTF8 accepted")
	}
	if e := DecodeStrictJSON([]byte(`{"content":{"summary":"\ud83d\ude80"}}`), target); e != nil {
		t.Fatal("valid surrogate pair rejected", e)
	}
}
func TestStrictJSONRequiresSemanticGate(t *testing.T) {
	r := &v1.SendContentRequest{}
	if e := DecodeStrictJSON([]byte(`{}`), r); e != nil {
		t.Fatal(e)
	}
	if ValidateSend(r, owner) == nil {
		t.Fatal("missing tool integrity accepted")
	}
}
func TestSnapshotSelector(t *testing.T) {
	r := &v1.GetContentSnapshotRequest{WorkspaceId: workspace, ThreadId: thread, PublishedMessageId: member}
	if e := ValidateSnapshotRequest(r); e != nil {
		t.Fatal(e)
	}
	for name, change := range map[string]func(*v1.GetContentSnapshotRequest){
		"missing message":   func(r *v1.GetContentSnapshotRequest) { r.PublishedMessageId = "" },
		"malformed message": func(r *v1.GetContentSnapshotRequest) { r.PublishedMessageId = "x" },
		"missing thread":    func(r *v1.GetContentSnapshotRequest) { r.ThreadId = "" },
		"missing workspace": func(r *v1.GetContentSnapshotRequest) { r.WorkspaceId = "" },
	} {
		c := proto.Clone(r).(*v1.GetContentSnapshotRequest)
		change(c)
		if ValidateSnapshotRequest(c) == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// The removed private-draft selector is rejected on the wire, not silently ignored.
	if DecodeStrictJSON([]byte(`{"workspaceId":"`+workspace+`","threadId":"`+thread+`","preparedMessage":{}}`), &v1.GetContentSnapshotRequest{}) == nil {
		t.Fatal("removed preparedMessage selector accepted")
	}
}

func TestCurrentFormatRules(t *testing.T) {
	next := &v1.AuthoredContent{
		FormatVersion: CurrentFormat, ExpectedAuthorUserId: owner, WorkspaceId: workspace,
		Title: "Thread title", OriginalDestinationIntent: "reply all", ExistingThreadId: proto.String(thread),
		Destination:     &v1.ContentDestination{Target: &v1.ContentDestination_ReplyAll{ReplyAll: true}},
		ContextMarkdown: "Recovered body", ReplyToMessageId: proto.String(anchor),
	}
	if _, err := FromProto(next); err != nil {
		t.Fatal(err)
	}
	blank := proto.CloneOf(next)
	blank.ContextMarkdown = " \t\u0085"
	if _, err := FromProto(blank); err == nil {
		t.Fatal("v3 accepted a blank body")
	}
	titled := proto.CloneOf(next)
	titled.Summary = "Removed message title"
	if _, err := FromProto(titled); err == nil {
		t.Fatal("v3 accepted a message title")
	}
	// Replies address the thread: reply-all needs an existing thread.
	orphan := proto.CloneOf(next)
	orphan.ExistingThreadId = nil
	if _, err := FromProto(orphan); err == nil {
		t.Fatal("reply-all without a thread accepted")
	}
	// The quote anchor is bound by the digest.
	plain := proto.CloneOf(next)
	plain.ReplyToMessageId = nil
	if bytes.Equal(contentDigest(t, next), contentDigest(t, plain)) {
		t.Fatal("quote anchor is not bound by the digest")
	}
}

func TestMilestoneReplyFormatV5(t *testing.T) {
	milestoneID := "99999999-9999-4999-8999-999999999999"
	base := &v1.AuthoredContent{
		FormatVersion:             MilestoneReplyFormat,
		ExpectedAuthorUserId:      owner,
		WorkspaceId:               workspace,
		ExistingThreadId:          proto.String(thread),
		Title:                     "Thread title",
		OriginalDestinationIntent: "reply all",
		Destination:               &v1.ContentDestination{Target: &v1.ContentDestination_ReplyAll{ReplyAll: true}},
		ContextMarkdown:           "Reviewing this milestone",
		ReplyToMilestoneId:        &milestoneID,
	}
	d0 := contentDigest(t, base)
	withAttach := proto.Clone(base).(*v1.AuthoredContent)
	withAttach.Attachments = []*v1.AttachmentDescriptor{testDescriptor()}
	d1 := contentDigest(t, withAttach)
	if bytes.Equal(d0, d1) {
		t.Fatal("v5 attachment change did not change digest")
	}
	if _, err := FromProto(withAttach); err != nil {
		t.Fatalf("v5 with attachment failed: %v", err)
	}
	for name, mutate := range map[string]func(*v1.AuthoredContent){
		"missing milestone anchor": func(c *v1.AuthoredContent) { c.ReplyToMilestoneId = nil },
		"both anchors":             func(c *v1.AuthoredContent) { c.ReplyToMessageId = proto.String(anchor) },
		"missing thread":           func(c *v1.AuthoredContent) { c.ExistingThreadId = nil },
		"v3 with milestone anchor": func(c *v1.AuthoredContent) { c.FormatVersion = CurrentFormat },
		"v4 with milestone anchor": func(c *v1.AuthoredContent) {
			c.FormatVersion = AttachmentFormat
			c.Attachments = []*v1.AttachmentDescriptor{testDescriptor()}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := proto.Clone(base).(*v1.AuthoredContent)
			mutate(bad)
			if _, err := FromProto(bad); err == nil {
				t.Fatalf("expected %s to be rejected", name)
			}
		})
	}
}
