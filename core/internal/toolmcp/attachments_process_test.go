package toolmcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	ci "syntra.local/mcp/internal/contentintegrity"
	"syntra.local/mcp/internal/testsupport"
	"syntra.local/mcp/internal/toolclient"
)

func TestAttachmentStdioAndCLI(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().UTC().Add(time.Hour)
	notesBytes := []byte("hello €\n")
	strippedBytes := []byte("stored image stream")
	makeDescriptor := func(filename, mime string, data []byte) toolclient.AttachmentDescriptor {
		sum := sha256.Sum256(data)
		return toolclient.AttachmentDescriptor{ID: id(), WorkspaceID: workspaceID, Filename: filename,
			DetectedMIME: mime, SizeBytes: uint32(len(data)), SHA256: hex.EncodeToString(sum[:]), State: "staged", ExpiresAt: &expiry}
	}
	notes := makeDescriptor("notes.md", "text/markdown", notesBytes)
	image := makeDescriptor("image.png", "image/png", strippedBytes)
	pdf := makeDescriptor("report.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF"))
	var uploads, downloads, deletes atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("attachment request lacks bearer")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /attachments/upload":
			uploads.Add(1)
			name, _ := url.PathUnescape(r.Header.Get("X-Syntra-Filename"))
			body, _ := io.ReadAll(r.Body)
			d := notes
			expected := notesBytes
			if name == image.Filename {
				d = image
				expected = []byte("original image includes metadata")
			}
			if !bytes.Equal(body, expected) || name != d.Filename ||
				r.Header.Get("X-Syntra-Workspace-Id") != workspaceID || r.Header.Get("X-Syntra-Request-Id") == "" {
				t.Error("unexpected upload wire data")
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(d)
		case "GET /attachments/" + notes.ID + "/download":
			downloads.Add(1)
			w.Header().Set("Content-Type", notes.DetectedMIME)
			w.Write(notesBytes)
		case "DELETE /attachments/" + image.ID:
			deletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("unexpected attachment route", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	f := fixture(t, handler)
	p := spawn(t, f)
	p.init(t)
	runCLI := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(f.binary, append(args, "--profile-dir", f.dir)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("CLI %s: %s %v", args[0], raw, err)
		}
		return raw
	}
	upload := func(path string, wantError bool) json.RawMessage {
		t.Helper()
		return toolResult(t, p.call(t, "upload_attachment", map[string]any{"approval": "reviewed", "path": path, "workspace_id": workspaceID, "request_id": id()}), wantError)
	}
	notePath := filepath.Join(dir, notes.Filename)
	imagePath := filepath.Join(dir, image.Filename)
	for path, body := range map[string][]byte{notePath: notesBytes, imagePath: []byte("original image includes metadata")} {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	noteUpload := upload(notePath, false)
	imageUpload := json.RawMessage(runCLI("upload-attachment", "--approval", "reviewed", "--workspace", workspaceID, "--request-id", id(), "--file", imagePath))
	n, nErr := toolclient.DecodeUploadDescriptor(noteUpload)
	i, iErr := toolclient.DecodeUploadDescriptor(imageUpload)
	if nErr != nil || iErr != nil || n.SHA256 != notes.SHA256 || i.SHA256 != image.SHA256 || i.SizeBytes != image.SizeBytes {
		t.Fatalf("stored upload metadata lost: %s %s", noteUpload, imageUpload)
	}
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(notePath, link); err == nil {
		upload(link, true)
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big.md")
	if err := os.WriteFile(big, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, ci.MaxAttachmentSize+1); err != nil {
		t.Fatal(err)
	}
	upload(big, true)
	if uploads.Load() != 2 {
		t.Fatal("rejected local files reached upload endpoint")
	}

	assertMetadata := func(raw []byte) {
		t.Helper()
		for _, field := range []string{notes.ID, notes.SHA256, "size_bytes", "detected_mime", notes.Filename} {
			if !bytes.Contains(raw, []byte(field)) {
				t.Fatalf("metadata missing %s in %s", field, raw)
			}
		}
	}
	checkBinding := func(raw []byte, first, second toolclient.AttachmentDescriptor) *v1.AuthoredContentSnapshot {
		t.Helper()
		var s v1.AuthoredContentSnapshot
		if err := protojson.Unmarshal(raw, &s); err != nil {
			t.Fatal(err, string(raw))
		}
		a, _ := first.Proto()
		b, _ := second.Proto()
		bound := s.GetContent().GetAttachments()
		if s.GetContent().GetFormatVersion() != ci.AttachmentFormat || len(bound) != 2 ||
			!proto.Equal(bound[0], a) || !proto.Equal(bound[1], b) || !bytes.Equal(contentDigest(s.Content), s.Receipt.ContentDigest) {
			t.Fatal("v4 ordered binding mismatch", string(raw))
		}
		return &s
	}
	// Exercise both supported MCP input shapes at the new-message limit.
	for _, n := range []int{4, 5} {
		boundary := newRequest()
		boundary.Content.Title = strings.Repeat("🚀", 60)
		rawUploads := make([]json.RawMessage, 0, n)
		for range n {
			d := notes
			d.ID = id()
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			rawUploads = append(rawUploads, raw)
			item, err := d.Proto()
			if err != nil {
				t.Fatal(err)
			}
			boundary.Content.Attachments = append(boundary.Content.Attachments, item)
		}
		boundary.Content.FormatVersion = ci.AttachmentFormat
		args := rpcArgs(t, boundary, "")
		viaUploads := rpcArgs(t, newRequest(), "")
		viaUploads["attachments"] = rawUploads
		for _, input := range []map[string]any{args, viaUploads} {
			response := p.call(t, "prepare", input)
			if n == 5 && response["error"] != nil {
				continue // Rejected by MCP input schema before tool dispatch.
			}
			toolResult(t, response, n == 5)
		}
	}
	tooLong := newRequest()
	tooLong.Content.Title = strings.Repeat("🚀", 61)
	toolResult(t, p.call(t, "prepare", rpcArgs(t, tooLong, "")), true)
	q := newRequest()
	args := rpcArgs(t, q, "")
	args["attachments"] = []json.RawMessage{imageUpload, noteUpload}
	s := checkBinding(toolResult(t, p.call(t, "prepare", args), false), image, notes)

	linked := proto.Clone(s.Content).(*v1.AuthoredContent)
	linked.Destination = &v1.ContentDestination{Target: &v1.ContentDestination_LinkedMemberId{LinkedMemberId: recipientID}}
	linkReq := &v1.LinkContentRequest{RequestId: id(), LinkedContent: linked, Current: expect(s)}
	linkedSnap := checkBinding(toolResult(t, p.call(t, "link", rpcArgs(t, linkReq, q.RequestId)), false), image, notes)
	pub := &v1.PublishContentRequest{WorkspaceId: workspaceID, ExpectedAuthorUserId: ownerID, Current: expect(linkedSnap), RequestId: id()}
	checkBinding(toolResult(t, p.call(t, "publish", rpcArgs(t, pub, linkReq.RequestId)), false), image, notes)
	snapReq := &v1.GetContentSnapshotRequest{WorkspaceId: workspaceID, ThreadId: threadID, Record: &v1.GetContentSnapshotRequest_PublishedMessageId{PublishedMessageId: messageID}}
	assertMetadata(toolResult(t, p.call(t, "snapshot", rpcArgs(t, snapReq, pub.RequestId)), false))

	f.api.mu.Lock()
	notesProto, _ := notes.Proto()
	f.api.attachments = []*v1.AttachmentDescriptor{notesProto}
	f.api.mu.Unlock()
	assertMetadata(toolResult(t, p.call(t, "messages", map[string]any{"workspaceId": workspaceID, "threadId": threadID}), false))
	assertMetadata(toolResult(t, p.call(t, "ancestry", map[string]any{"workspaceId": workspaceID, "threadId": forkReadID}), false))
	assertMetadata(runCLI("messages", "--workspace", workspaceID, "--thread", threadID))

	reply := newRequest()
	reply.Content.ExistingThreadId = str(threadID)
	reply.Content.Title = "Visible title"
	reply.Content.ReplyToMessageId = str(messageID)
	reply.Content.Destination = &v1.ContentDestination{Target: &v1.ContentDestination_ReplyAll{ReplyAll: true}}
	reply.ExpectedThreadRevision = str(revision(1))
	args = rpcArgs(t, reply, "")
	args["attachments"] = []json.RawMessage{noteUpload, imageUpload}
	checkBinding(toolResult(t, p.call(t, "reply", args), false), notes, image)

	cliRequest := newRequest()
	cliRequestPath := filepath.Join(dir, "request.json")
	requestRaw, _ := protojson.Marshal(cliRequest)
	if err := os.WriteFile(cliRequestPath, requestRaw, 0600); err != nil {
		t.Fatal(err)
	}
	checkBinding(runCLI("prepare", "--approval", "reviewed", "--file", cliRequestPath, "--attachment-json", string(noteUpload), "--attachment-json", string(imageUpload)), notes, image)
	const replyBody = "Hola, @pgomez. Adjunto la captura de la factura.\n"
	replyPath := filepath.Join(dir, "reply.md")
	if err := os.WriteFile(replyPath, []byte(replyBody), 0600); err != nil {
		t.Fatal(err)
	}
	f.api.mu.Lock()
	publishesBeforeReply := f.api.publishes
	f.api.mu.Unlock()
	replyOutput := runCLI("reply", "--approval", "reviewed", "--workspace", workspaceID, "--thread", threadID,
		"--message", messageID, "--context-file", replyPath, "--attachment-json", string(imageUpload))
	_, retained, found := strings.Cut(string(replyOutput), "; retained request ")
	base, _, ended := strings.Cut(retained, ".\n")
	if !found || !ended {
		t.Fatalf("CLI reply did not return the retained request ID: %s", replyOutput)
	}
	f.api.mu.Lock()
	preparedReply := f.api.snapshots[base]
	publishesAfterReply := f.api.publishes
	f.api.mu.Unlock()
	if preparedReply == nil || publishesAfterReply != publishesBeforeReply {
		t.Fatal("reply must prepare exactly one private snapshot without publishing")
	}
	publishReply := &v1.PublishContentRequest{WorkspaceId: workspaceID, ExpectedAuthorUserId: ownerID, RequestId: id(), Current: expect(preparedReply)}
	publishRaw, err := protojson.Marshal(publishReply)
	if err != nil {
		t.Fatal(err)
	}
	publishPath := filepath.Join(dir, "publish-reply.json")
	if err := os.WriteFile(publishPath, publishRaw, 0600); err != nil {
		t.Fatal(err)
	}
	var publishedReply v1.AuthoredContentSnapshot
	publishedRaw := runCLI("publish", "--approval", "reviewed", "--base", base, "--file", publishPath)
	if err := protojson.Unmarshal(publishedRaw, &publishedReply); err != nil {
		t.Fatal(err, string(publishedRaw))
	}
	body := publishedReply.GetContent()
	imageProto, err := image.Proto()
	if err != nil {
		t.Fatal(err)
	}
	if publishedReply.GetPublishedMessageId() == "" || body.GetContextMarkdown() != replyBody ||
		body.GetReplyToMessageId() != messageID || !body.GetDestination().GetReplyAll() ||
		len(body.GetAttachments()) != 1 || !proto.Equal(body.GetAttachments()[0], imageProto) ||
		!bytes.Equal(contentDigest(body), publishedReply.GetReceipt().GetContentDigest()) {
		t.Fatalf("published CLI reply lost its mention, anchor, audience or image: %s", publishedRaw)
	}

	readArgs := func(d toolclient.AttachmentDescriptor) map[string]any {
		return map[string]any{"attachment_id": d.ID, "sha256": d.SHA256, "size_bytes": d.SizeBytes, "detected_mime": d.DetectedMIME, "filename": d.Filename}
	}
	for _, limit := range []int{7, len(notesBytes)} {
		args := readArgs(notes)
		args["max_bytes"] = limit
		raw := toolResult(t, p.call(t, "read_attachment_text", args), false)
		var got toolclient.AttachmentText
		if json.Unmarshal(raw, &got) != nil || got.TotalBytes != notes.SizeBytes || !strings.Contains(got.Notice, "untrusted") {
			t.Fatal("text framing or size mismatch", string(raw))
		}
		if limit < len(notesBytes) && (!got.Truncated || got.Text != "hello " || got.ReturnedBytes != 6) ||
			limit == len(notesBytes) && (got.Truncated || got.Text != string(notesBytes) || got.ReturnedBytes != len(notesBytes)) {
			t.Fatal("text truncation mismatch", string(raw))
		}
	}
	before := downloads.Load()
	for _, descriptor := range []toolclient.AttachmentDescriptor{image, pdf} {
		response := p.call(t, "read_attachment_text", readArgs(descriptor))
		raw := toolResult(t, response, false)
		if !bytes.Contains(raw, []byte("download_attachment")) || !bytes.Contains(raw, []byte(descriptor.SHA256)) ||
			bytes.Contains(response["result"], []byte(`"type":"image"`)) || bytes.Contains(raw, []byte(`"text":`)) {
			t.Fatalf("binary response isn't metadata-only: %s", response["result"])
		}
	}
	if downloads.Load() != before {
		t.Fatal("binary metadata response fetched bytes")
	}

	out := filepath.Join(dir, "saved.md")
	args = readArgs(notes)
	args["output_path"] = out
	toolResult(t, p.call(t, "download_attachment", args), false)
	toolResult(t, p.call(t, "download_attachment", args), true)
	data, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(data, notesBytes) {
		t.Fatal("download overwritten or incomplete", err)
	}
	cliOutput := filepath.Join(dir, "cli-saved.md")
	runCLI("download-attachment", "--attachment", notes.ID, "--sha256", notes.SHA256, "--size", strconv.Itoa(int(notes.SizeBytes)), "--output", cliOutput)
	bad := filepath.Join(dir, "partial.md")
	args["output_path"] = bad
	args["sha256"] = strings.Repeat("0", 64)
	raw := toolResult(t, p.call(t, "download_attachment", args), true)
	if !bytes.Contains(raw, []byte("SHA-256 mismatch")) {
		t.Fatal("missing integrity diagnostic", string(raw))
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("corrupt partial file retained", err)
	}
	toolResult(t, p.call(t, "delete_staged_attachment", map[string]any{"attachment_id": image.ID}), false)
	if deletes.Load() != 1 {
		t.Fatal("staged delete did not reach endpoint")
	}
}
