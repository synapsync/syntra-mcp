package toolclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	ci "syntra.local/mcp/internal/contentintegrity"
)

func TestAttachmentFilesAndVerifiedTransfer(t *testing.T) {
	data := bytes.Repeat([]byte("a€"), 1<<19)
	sum := sha256.Sum256(data)
	id := uid(28)
	now := time.Now().UTC()
	d := AttachmentDescriptor{ID: id, WorkspaceID: workspaceID, Filename: "café %.md", DetectedMIME: "text/markdown",
		SizeBytes: uint32(len(data)), SHA256: hex.EncodeToString(sum[:]), State: "staged", ExpiresAt: &now}
	var uploads, gets, deletes atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("missing bearer")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /attachments/upload":
			uploads.Add(1)
			filename, err := url.PathUnescape(r.Header.Get("X-Syntra-Filename"))
			body, readErr := io.ReadAll(r.Body)
			if err != nil || readErr != nil || filename != d.Filename || string(body) != "local bytes" ||
				r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("X-Syntra-Workspace-Id") != workspaceID ||
				r.Header.Get("X-Syntra-Request-Id") != uid(29) {
				t.Error("upload contract mismatch")
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(d)
		case "GET /attachments/" + id + "/download":
			gets.Add(1)
			w.Header().Set("Content-Type", d.DetectedMIME)
			w.Write(data)
		case "DELETE /attachments/" + id:
			deletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	app, _, _, _ := setupContent(t, handler)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, d.Filename)
	if err := os.WriteFile(path, []byte("local bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := app.UploadAttachment(t.Context(), workspaceID, uid(29), path)
	if err != nil || got.SHA256 != d.SHA256 || got.SizeBytes != d.SizeBytes {
		t.Fatalf("expected stored descriptor: %+v %v", got, err)
	}
	p, err := got.Proto()
	if err != nil || !bytes.Equal(p.GetSha256(), sum[:]) {
		t.Fatalf("raw digest: %v", err)
	}

	big := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(big, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, ci.MaxAttachmentSize+1); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(dir, "folder.md")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	bad := []string{"", big, directory, filepath.Join(dir, "script.exe")}
	link := filepath.Join(dir, "link.md")
	linkDir := filepath.Join(dir, "link-dir")
	if err := os.Symlink(path, link); err == nil {
		bad = append(bad, link)
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, linkDir); err == nil {
		bad = append(bad, filepath.Join(linkDir, d.Filename))
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	for _, candidate := range bad {
		if _, err := app.UploadAttachment(t.Context(), workspaceID, uid(29), candidate); !errors.Is(err, ErrAttachment) {
			t.Errorf("expected rejection of %q: %v", candidate, err)
		}
	}
	if uploads.Load() != 1 {
		t.Fatal("unsafe upload reached attachment endpoint")
	}

	dest := filepath.Join(dir, "saved.md")
	if err := app.DownloadAttachment(t.Context(), got, dest); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(saved, data) {
		t.Fatal("saved data mismatch", err)
	}
	if info, err := os.Stat(dest); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("output permissions", err)
	}
	for _, target := range []string{dest, directory, link, dir + "/../outside.md", filepath.Join(linkDir, "escape.md")} {
		if err := app.DownloadAttachment(t.Context(), got, target); !errors.Is(err, ErrAttachment) {
			t.Errorf("download must reject %q: %v", target, err)
		}
	}
	if gets.Load() != 1 {
		t.Fatal("unsafe destination reached attachment endpoint")
	}

	for _, bad := range []AttachmentDescriptor{
		{ID: id, SizeBytes: got.SizeBytes, SHA256: strings.Repeat("0", 64)},
		{ID: id, SizeBytes: got.SizeBytes - 1, SHA256: got.SHA256},
		{ID: id, SizeBytes: got.SizeBytes + 1, SHA256: got.SHA256},
	} {
		target := filepath.Join(dir, "partial.md")
		if err := app.DownloadAttachment(t.Context(), bad, target); !errors.Is(err, ErrAttachmentIntegrity) {
			t.Fatalf("bad download accepted: %v", err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("partial output retained: %v", err)
		}
	}
	out, err := app.ReadTextAttachment(t.Context(), got, 3)
	if err != nil || out.Text != "a" || !out.Truncated || out.ReturnedBytes != 1 || out.TotalBytes != got.SizeBytes {
		t.Fatalf("UTF-8 truncation: %+v %v", out, err)
	}
	out, err = app.ReadTextAttachment(t.Context(), got, 0)
	if err != nil || !out.Truncated || out.ReturnedBytes != DefaultAttachmentTextBytes ||
		out.Text != string(data[:DefaultAttachmentTextBytes]) {
		t.Fatalf("default text cap or UTF-8 boundary: %v", err)
	}
	if _, err := app.ReadTextAttachment(t.Context(), got, MaxAttachmentTextBytes+1); !errors.Is(err, ErrAttachment) {
		t.Fatalf("text cap not enforced: %v", err)
	}
	if err := app.DeleteStagedAttachment(t.Context(), id); err != nil || deletes.Load() != 1 {
		t.Fatalf("staged deletion: %v", err)
	}
}

func TestAttachmentBindingAndRetainedRetry(t *testing.T) {
	app, f, _, _ := setupContent(t)
	q := request()
	first := AttachmentDescriptor{ID: uid(12), WorkspaceID: workspaceID, Filename: "image.png", DetectedMIME: "image/png", SizeBytes: 42, SHA256: strings.Repeat("ab", 32)}
	second := AttachmentDescriptor{ID: uid(13), WorkspaceID: workspaceID, Filename: "notes.md", DetectedMIME: "text/markdown", SizeBytes: 7, SHA256: strings.Repeat("bc", 32)}
	if err := BindAttachments(q.Content, []AttachmentDescriptor{second, first}); err != nil {
		t.Fatal(err)
	}
	s, err := app.Publish(t.Context(), q)
	if err != nil || s.GetContent().GetFormatVersion() != ci.AttachmentFormat || !proto.Equal(s.GetContent(), q.Content) {
		t.Fatalf("v4 send: %v", err)
	}
	attachment := s.Content.Attachments[0]
	if attachment.Id != second.ID || !bytes.Equal(attachment.Sha256, bytes.Repeat([]byte{0xbc}, 32)) {
		t.Fatalf("ordered stored hash mismatch: %v", attachment)
	}
	f.mu.Lock()
	captured := f.attempts[q.RequestId].(*v1.SendContentRequest)
	f.mu.Unlock()
	if !bytes.Equal(captured.ExpectedContentDigest, s.Receipt.ContentDigest) {
		t.Fatal("digest not sent")
	}
	reversed := proto.Clone(q.Content).(*v1.AuthoredContent)
	reversed.Attachments[0], reversed.Attachments[1] = reversed.Attachments[1], reversed.Attachments[0]
	if hash, err := digest(reversed); err != nil || bytes.Equal(hash, s.Receipt.ContentDigest) {
		t.Fatalf("order not bound: %v", err)
	}
	retried, err := app.Retry(t.Context(), q.RequestId)
	if err != nil || !proto.Equal(retried, s) {
		t.Fatalf("exact v4 retry: %v", err)
	}
}

func TestArchiveAttachmentsUploadLimitAndTextRejection(t *testing.T) {
	cases := []struct {
		filename string
		mime     string
		data     []byte
	}{
		{"Syntra-F1-F16-Markdown.zip", "application/zip", []byte("PK\x03\x04\x14\x00\x00\x00")},
		{"bundle.tar.gz", "application/gzip", []byte("\x1f\x8b\x08\x00tarball")},
		{"bundle.tgz", "application/gzip", []byte("\x1f\x8b\x08\x00tgz")},
		{"bundle.gz", "application/gzip", []byte("\x1f\x8b\x08\x00gz")},
		{"bundle.tar", "application/x-tar", append(make([]byte, 257), []byte("ustar\x00")...)},
		{"bundle.7z", "application/x-7z-compressed", []byte("7z\xbc\xaf\x27\x1c\x00\x04")},
		{"bundle.rar", "application/vnd.rar", []byte("Rar!\x1a\x07\x01\x00")},
		{"bundle.bz2", "application/x-bzip2", []byte("BZh9payload")},
		{"bundle.tbz2", "application/x-bzip2", []byte("BZh9tbz2")},
		{"bundle.tar.bz2", "application/x-bzip2", []byte("BZh9tarbz2")},
		{"bundle.xz", "application/x-xz", []byte("\xfd7zXZ\x00xz")},
		{"bundle.txz", "application/x-xz", []byte("\xfd7zXZ\x00txz")},
		{"bundle.tar.xz", "application/x-xz", []byte("\xfd7zXZ\x00tarxz")},
		{"bundle.zst", "application/zstd", []byte("\x28\xb5\x2f\xfdzst")},
		{"bundle.tar.zst", "application/zstd", []byte("\x28\xb5\x2f\xfdtarzst")},
	}

	now := time.Now().UTC()
	var uploads atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/attachments/upload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		uploads.Add(1)
		filename, err := url.PathUnescape(r.Header.Get("X-Syntra-Filename"))
		body, readErr := io.ReadAll(r.Body)
		if err != nil || readErr != nil {
			t.Errorf("upload read error: %v %v", err, readErr)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sum := sha256.Sum256(body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(AttachmentDescriptor{
			ID:           uid(40),
			WorkspaceID:  workspaceID,
			Filename:     filename,
			DetectedMIME: attachmentMIME(filename),
			SizeBytes:    uint32(len(body)),
			SHA256:       hex.EncodeToString(sum[:]),
			State:        "staged",
			ExpiresAt:    &now,
		})
	})

	app, _, _, _ := setupContent(t, handler)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for i, tc := range cases {
		if got := attachmentMIME(tc.filename); got != tc.mime {
			t.Fatalf("%s: attachmentMIME = %q, want %q", tc.filename, got, tc.mime)
		}
		p := filepath.Join(dir, tc.filename)
		if err := os.WriteFile(p, tc.data, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := app.UploadAttachment(t.Context(), workspaceID, uid(50+i), p)
		if err != nil {
			t.Fatalf("%s: upload failed: %v", tc.filename, err)
		}
		if got.DetectedMIME != tc.mime || got.Filename != tc.filename {
			t.Fatalf("%s: unexpected descriptor: %+v", tc.filename, got)
		}
		if _, err := app.ReadTextAttachment(t.Context(), got, 1024); !errors.Is(err, ErrAttachmentBinary) {
			t.Fatalf("%s: expected ErrAttachmentBinary from ReadTextAttachment, got %v", tc.filename, err)
		}
	}

	// Verify 30 MiB archive is accepted and >30 MiB is rejected before hitting the HTTP endpoint.
	atLimit := filepath.Join(dir, "exact-30mib.zip")
	if err := os.WriteFile(atLimit, []byte("PK\x03\x04"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(atLimit, ci.MaxArchiveAttachmentSize); err != nil {
		t.Fatal(err)
	}
	if _, err := app.UploadAttachment(t.Context(), workspaceID, uid(80), atLimit); err != nil {
		t.Fatalf("30 MiB archive rejected: %v", err)
	}

	overLimit := filepath.Join(dir, "over-30mib.zip")
	if err := os.WriteFile(overLimit, []byte("PK\x03\x04"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(overLimit, ci.MaxArchiveAttachmentSize+1); err != nil {
		t.Fatal(err)
	}
	before := uploads.Load()
	if _, err := app.UploadAttachment(t.Context(), workspaceID, uid(81), overLimit); !errors.Is(err, ErrAttachment) {
		t.Fatalf(">30 MiB archive accepted: %v", err)
	}
	if uploads.Load() != before {
		t.Fatal("oversized archive reached upload endpoint")
	}
}

func TestHTMLAttachmentsUploadLimitAndTextRead(t *testing.T) {
	htmlBody := []byte("<!DOCTYPE html><html><body><h1>Report café</h1></body></html>")
	htmBody := []byte("<html><body><p>Summary</p></body></html>")
	bodies := map[string][]byte{
		uid(90): htmlBody,
		uid(91): htmBody,
	}
	now := time.Now().UTC()
	var uploads atomic.Int32
	nextID := map[string]string{
		"report.html": uid(90),
		"legacy.htm":  uid(91),
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/attachments/upload":
			uploads.Add(1)
			filename, err := url.PathUnescape(r.Header.Get("X-Syntra-Filename"))
			body, readErr := io.ReadAll(r.Body)
			if err != nil || readErr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id := nextID[filename]
			if id == "" {
				id = uid(92)
			}
			sum := sha256.Sum256(body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(AttachmentDescriptor{
				ID:           id,
				WorkspaceID:  workspaceID,
				Filename:     filename,
				DetectedMIME: attachmentMIME(filename),
				SizeBytes:    uint32(len(body)),
				SHA256:       hex.EncodeToString(sum[:]),
				State:        "staged",
				ExpiresAt:    &now,
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/download"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/attachments/"), "/download")
			data, ok := bodies[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	app, _, _, _ := setupContent(t, handler)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct {
		filename string
		data     []byte
	}{
		{"report.html", htmlBody},
		{"legacy.htm", htmBody},
	} {
		if got := attachmentMIME(tc.filename); got != "text/html" {
			t.Fatalf("%s: attachmentMIME = %q, want text/html", tc.filename, got)
		}
		p := filepath.Join(dir, tc.filename)
		if err := os.WriteFile(p, tc.data, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := app.UploadAttachment(t.Context(), workspaceID, uid(93+i), p)
		if err != nil {
			t.Fatalf("%s: upload failed: %v", tc.filename, err)
		}
		if got.DetectedMIME != "text/html" || got.Filename != tc.filename {
			t.Fatalf("%s: unexpected descriptor: %+v", tc.filename, got)
		}
		out, err := app.ReadTextAttachment(t.Context(), got, 0)
		if err != nil {
			t.Fatalf("%s: ReadTextAttachment failed: %v", tc.filename, err)
		}
		if out.Text != string(tc.data) || out.Truncated || out.Notice == "" {
			t.Fatalf("%s: unexpected ReadTextAttachment output: %+v", tc.filename, out)
		}
	}

	// Verify 10 MiB HTML is accepted and >10 MiB is rejected before hitting HTTP.
	atLimit := filepath.Join(dir, "exact-10mib.html")
	if err := os.WriteFile(atLimit, []byte("<!DOCTYPE html>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(atLimit, ci.MaxAttachmentSize); err != nil {
		t.Fatal(err)
	}
	if _, err := app.UploadAttachment(t.Context(), workspaceID, uid(96), atLimit); err != nil {
		t.Fatalf("10 MiB HTML rejected: %v", err)
	}

	overLimit := filepath.Join(dir, "over-10mib.html")
	if err := os.WriteFile(overLimit, []byte("<!DOCTYPE html>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(overLimit, ci.MaxAttachmentSize+1); err != nil {
		t.Fatal(err)
	}
	before := uploads.Load()
	if _, err := app.UploadAttachment(t.Context(), workspaceID, uid(97), overLimit); !errors.Is(err, ErrAttachment) {
		t.Fatalf(">10 MiB HTML accepted: %v", err)
	}
	if uploads.Load() != before {
		t.Fatal("oversized HTML reached upload endpoint")
	}
}
