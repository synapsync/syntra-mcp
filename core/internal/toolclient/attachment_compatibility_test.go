package toolclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

type attachmentCompatibilityTransport struct {
	client *http.Client
	t      *testing.T
	legacy protoreflect.FileDescriptor
}

func (c attachmentCompatibilityTransport) Do(request *http.Request) (*http.Response, error) {
	c.t.Helper()
	if request.Header.Get("Content-Type") != "application/proto" {
		c.t.Fatalf("installed client transport defaults changed: %s", request.Header.Get("Content-Type"))
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(raw))
	if response.Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		raw, err = io.ReadAll(reader)
		reader.Close()
		if err != nil {
			return nil, err
		}
	}
	name := protoreflect.Name("GetThreadResponse")
	if strings.HasSuffix(request.URL.Path, "/ListMessages") {
		name = "ListMessagesResponse"
	}
	legacy := dynamicpb.NewMessage(c.legacy.Messages().ByName(name))
	if err := proto.Unmarshal(raw, legacy); err != nil {
		c.t.Fatalf("pre-attachment binary client rejected response: %v", err)
	}
	if name == "ListMessagesResponse" {
		for _, field := range []protoreflect.Name{"prepared_messages", "messages"} {
			list := legacy.Get(legacy.Descriptor().Fields().ByName(field)).List()
			if list.Len() != 1 || len(list.Get(0).Message().GetUnknown()) == 0 {
				c.t.Fatalf("old binary schema lost the message or failed to preserve its unknown %s metadata", field)
			}
		}
	}
	return response, nil
}

type attachmentCompatibilityService struct {
	syntrav1connect.UnimplementedMessageServiceHandler
	syntrav1connect.UnimplementedThreadServiceHandler
	messages *v1.ListMessagesResponse
}

func (s attachmentCompatibilityService) ListMessages(context.Context, *connect.Request[v1.ListMessagesRequest]) (*connect.Response[v1.ListMessagesResponse], error) {
	return connect.NewResponse(s.messages), nil
}

func (s attachmentCompatibilityService) GetThread(context.Context, *connect.Request[v1.GetThreadRequest]) (*connect.Response[v1.GetThreadResponse], error) {
	return connect.NewResponse(&v1.GetThreadResponse{Thread: &v1.Thread{Id: uid(1)}}), nil
}

func TestInstalledClientAttachmentResponseCompatibility(t *testing.T) {
	// Model the installed schema by removing only the two new fields. This
	// keeps the old field numbers and the same Connect request/response types.
	file := protodesc.ToFileDescriptorProto(v1.File_syntra_v1_collaboration_proto)
	for _, m := range file.MessageType {
		if m.GetName() != "PublishedMessage" && m.GetName() != "PreparedMessage" {
			continue
		}
		found := false
		for i, field := range m.Field {
			if field.GetName() == "attachments" {
				m.Field = append(m.Field[:i], m.Field[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s has no attachments field", m.GetName())
		}
	}
	legacy, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	d := &v1.AttachmentDescriptor{Id: uid(2), Sha256: make([]byte, 32), SizeBytes: 1, DetectedMime: "text/plain", Filename: "report.txt"}
	s := attachmentCompatibilityService{messages: &v1.ListMessagesResponse{
		Messages:         []*v1.PublishedMessage{{Id: uid(3), Attachments: []*v1.AttachmentDescriptor{d}}},
		PreparedMessages: []*v1.PreparedMessage{{Id: uid(4), Attachments: []*v1.AttachmentDescriptor{d}}},
	}}
	mux := http.NewServeMux()
	mux.Handle(syntrav1connect.NewThreadServiceHandler(s))
	mux.Handle(syntrav1connect.NewMessageServiceHandler(s))
	server := httptest.NewServer(mux)
	defer server.Close()
	client := attachmentCompatibilityTransport{client: server.Client(), t: t, legacy: legacy}
	threads := syntrav1connect.NewThreadServiceClient(client, server.URL, RPCOptions()...)
	if response, err := threads.GetThread(t.Context(), connect.NewRequest(&v1.GetThreadRequest{})); err != nil || response.Msg.Thread.Id != uid(1) {
		t.Fatalf("thread read failed: %v", err)
	}
	messages := syntrav1connect.NewMessageServiceClient(client, server.URL, RPCOptions()...)
	if response, err := messages.ListMessages(t.Context(), connect.NewRequest(&v1.ListMessagesRequest{})); err != nil || !proto.Equal(response.Msg, s.messages) {
		t.Fatalf("current binary message read failed: %v", err)
	}
	raw, err := protojson.Marshal(s.messages)
	if err != nil {
		t.Fatal(err)
	}
	oldList := dynamicpb.NewMessage(legacy.Messages().ByName("ListMessagesResponse"))
	if err := protojson.Unmarshal(raw, oldList); err == nil {
		t.Fatal("strict legacy protobuf JSON unexpectedly accepted unknown attachments")
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(raw, oldList); err != nil {
		t.Fatalf("forward-compatible response decoding failed: %v", err)
	}
}
