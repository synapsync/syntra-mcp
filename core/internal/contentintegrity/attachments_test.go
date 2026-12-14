package contentintegrity

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

func testDescriptor() *v1.AttachmentDescriptor {
	return &v1.AttachmentDescriptor{Id: "55555555-5555-4555-8555-555555555555",
		Sha256: bytes.Repeat([]byte{0xfe}, 32), SizeBytes: 1, DetectedMime: "text/plain", Filename: "café.txt"}
}

func testV4() *v1.AuthoredContent {
	return &v1.AuthoredContent{
		FormatVersion: AttachmentFormat, ExpectedAuthorUserId: "11111111-1111-4111-8111-111111111111",
		WorkspaceId: "22222222-2222-4222-8222-222222222222", Title: "Subject", OriginalDestinationIntent: "Member",
		Destination:     &v1.ContentDestination{Target: &v1.ContentDestination_UnlinkedLabel{UnlinkedLabel: "Member"}},
		ContextMarkdown: "Body", Attachments: []*v1.AttachmentDescriptor{testDescriptor()},
	}
}

func testContentDigest(t *testing.T, m *v1.AuthoredContent) []byte {
	t.Helper()
	c, err := FromProto(m)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Digest(c)
	if err != nil {
		t.Fatal(err)
	}
	return d[:]
}

func TestAttachmentFormatsAndStrictWire(t *testing.T) {
	v4 := testV4()
	v3 := proto.CloneOf(v4)
	v3.FormatVersion, v3.Attachments = CurrentFormat, nil
	next := proto.CloneOf(v4)
	next.Attachments = append(next.Attachments, proto.CloneOf(next.Attachments[0]))
	if _, err := FromProto(next); err == nil {
		t.Fatal("duplicate attachment accepted")
	}
	next = proto.CloneOf(v4)
	next.FormatVersion = CurrentFormat
	if _, err := FromProto(next); err == nil {
		t.Fatal("v3 accepted an attachment")
	}
	next = proto.CloneOf(v3)
	next.FormatVersion = AttachmentFormat
	if _, err := FromProto(next); err == nil {
		t.Fatal("v4 accepted zero attachments")
	}
	r := &v1.SendContentRequest{Content: v4, RequestId: v4.Attachments[0].Id, ExpectedContentDigest: testContentDigest(t, v4)}
	data, err := protojson.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := DecodeStrictJSON(data, &v1.SendContentRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []string{
		`"filename":"bad","filename":"café.txt"`,
		`"unknown":"bad","filename":"café.txt"`,
		`"filename":null`,
		`"file_name":"café.txt"`,
	} {
		bad := bytes.Replace(data, []byte(`"filename":"café.txt"`), []byte(patch), 1)
		if bytes.Equal(bad, data) || DecodeStrictJSON(bad, &v1.SendContentRequest{}) == nil {
			t.Fatalf("invalid descriptor accepted: %s", patch)
		}
	}
	v4.Attachments[0].ProtoReflect().SetUnknown([]byte{0x30, 1})
	if ValidateSend(r, v4.ExpectedAuthorUserId) == nil {
		t.Fatal("unknown binary descriptor field accepted")
	}
}

func TestV4SendBindsDescriptors(t *testing.T) {
	content := testV4()
	r := &v1.SendContentRequest{Content: content, ExpectedContentDigest: testContentDigest(t, content), RequestId: content.Attachments[0].Id}
	if err := ValidateSend(r, content.ExpectedAuthorUserId); err != nil {
		t.Fatal(err)
	}
	// A valid digest of different descriptors is a different send; the old digest no longer binds it.
	changed := proto.CloneOf(r)
	changed.Content.Attachments[0].Filename = "changed.txt"
	if err := ValidateSend(changed, content.ExpectedAuthorUserId); err == nil {
		t.Fatal("send accepted a changed attachment under the old digest")
	}
	changed.ExpectedContentDigest = testContentDigest(t, changed.Content)
	if err := ValidateSend(changed, content.ExpectedAuthorUserId); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(changed.ExpectedContentDigest, r.ExpectedContentDigest) {
		t.Fatal("attachment change did not change the digest")
	}
}

func TestV4WorstCaseSnapshotSize(t *testing.T) {
	content := testV4()
	content.ExistingThreadId = proto.String(content.WorkspaceId)
	content.ProjectId = proto.String(content.WorkspaceId)
	content.ReplyToMessageId = proto.String(content.WorkspaceId)
	content.Title = strings.Repeat("x", 1024)
	content.OriginalDestinationIntent = strings.Repeat("x", 1024)
	content.ContextMarkdown = strings.Repeat("é", 65536)
	set := &v1.LinkedMemberSet{}
	content.Destination.Target = &v1.ContentDestination_LinkedMemberSet{LinkedMemberSet: set}
	content.Attachments = nil
	for i := 1; i <= MaxAttachments; i++ {
		a := testDescriptor()
		a.Id = fmt.Sprintf("55555555-5555-4555-8555-%012d", i)
		a.Filename = strings.Repeat("📎", 255)
		a.SizeBytes, a.DetectedMime = MaxAttachmentSize, "application/json"
		content.Attachments = append(content.Attachments, a)
		set.MemberIds = append(set.MemberIds, a.Id)
	}
	digest := testContentDigest(t, content)
	snapshot := &v1.AuthoredContentSnapshot{
		Content: content, ThreadRevision: strings.Repeat("A", 43),
		Receipt: &v1.ContentProvenanceReceipt{
			ContentDigest: digest, OwnerUserId: content.ExpectedAuthorUserId, ConnectionId: proto.String(content.WorkspaceId),
			RequestId: content.WorkspaceId, ThreadId: content.WorkspaceId,
			ClientReported: &v1.ClientReportedProvenance{
				Provider: proto.String(strings.Repeat("x", 256)), Model: proto.String(strings.Repeat("x", 256)),
				Tool: proto.String(strings.Repeat("x", 256)), Run: proto.String(strings.Repeat("x", 256)),
			},
		},
		PublishedMessageId: content.WorkspaceId,
	}
	raw, err := proto.Marshal(snapshot)
	if err != nil || len(raw) > 160000 {
		t.Fatalf("snapshot size %d: %v", len(raw), err)
	}
	t.Logf("worst-case v4 snapshot: %d / 160000 bytes", len(raw))
}

func TestArchiveAttachmentsSizeLimitAndMIME(t *testing.T) {
	if MaxArchiveAttachmentSize != 31457280 {
		t.Fatalf("unexpected MaxArchiveAttachmentSize: %d", MaxArchiveAttachmentSize)
	}
	archives := []struct {
		mime, filename string
	}{
		{"application/zip", "Syntra-F1-F16-Markdown.zip"},
		{"application/gzip", "bundle.tar.gz"},
		{"application/x-tar", "bundle.tar"},
		{"application/x-7z-compressed", "bundle.7z"},
		{"application/vnd.rar", "bundle.rar"},
		{"application/x-bzip2", "bundle.tar.bz2"},
		{"application/x-xz", "bundle.tar.xz"},
		{"application/zstd", "bundle.tar.zst"},
	}
	for _, tc := range archives {
		if got := AttachmentSizeLimit(tc.mime); got != MaxArchiveAttachmentSize {
			t.Fatalf("%s: limit %d, want %d", tc.mime, got, MaxArchiveAttachmentSize)
		}
		v4 := testV4()
		v4.Attachments[0].DetectedMime = tc.mime
		v4.Attachments[0].Filename = tc.filename
		v4.Attachments[0].SizeBytes = MaxArchiveAttachmentSize
		if _, err := FromProto(v4); err != nil {
			t.Fatalf("%s at 30 MiB rejected: %v", tc.mime, err)
		}
		v4.Attachments[0].SizeBytes = MaxArchiveAttachmentSize + 1
		if _, err := FromProto(v4); err == nil {
			t.Fatalf("%s above 30 MiB accepted", tc.mime)
		}
	}
	if AttachmentSizeLimit("video/mp4") != 100_000_000 || AttachmentSizeLimit("text/plain") != MaxAttachmentSize {
		t.Fatal("existing size limits changed")
	}
}

func TestHTMLAttachmentsSizeLimitAndMIME(t *testing.T) {
	if got := AttachmentSizeLimit("text/html"); got != MaxAttachmentSize {
		t.Fatalf("text/html limit = %d, want %d", got, MaxAttachmentSize)
	}
	v4 := testV4()
	v4.Attachments[0].DetectedMime = "text/html"
	v4.Attachments[0].Filename = "report.html"
	v4.Attachments[0].SizeBytes = MaxAttachmentSize
	if _, err := FromProto(v4); err != nil {
		t.Fatalf("text/html at 10 MiB rejected: %v", err)
	}
	v4.Attachments[0].SizeBytes = MaxAttachmentSize + 1
	if _, err := FromProto(v4); err == nil {
		t.Fatal("text/html above 10 MiB accepted")
	}
}
