package toolclient

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

type shortLinkService struct {
	syntrav1connect.UnimplementedThreadServiceHandler
}

func (shortLinkService) ResolveShortLink(_ context.Context, r *connect.Request[v1.ResolveShortLinkRequest]) (*connect.Response[v1.ResolveShortLinkResponse], error) {
	if r.Msg.Code != "K7M4DR8XQA" || r.Header().Get("Authorization") != "Bearer fixture" {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("unavailable"))
	}
	message := uid(3)
	return connect.NewResponse(&v1.ResolveShortLinkResponse{WorkspaceId: uid(1), ThreadId: uid(2), MessageId: &message}), nil
}

func TestResolveShortLink(t *testing.T) {
	_, handler := syntrav1connect.NewThreadServiceHandler(shortLinkService{})
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewClient(server.URL, roots)
	if err != nil {
		t.Fatal(err)
	}
	profile := Profile{Secret: "fixture"}
	ids, err := ResolveLink(t.Context(), client, profile, LinkIDs{ShortCode: "K7M4DR8XQA"})
	if err != nil || ids != (LinkIDs{WorkspaceID: uid(1), ThreadID: uid(2), MessageID: uid(3)}) {
		t.Fatalf("ResolveLink = %+v, %v", ids, err)
	}
	if _, err := ResolveLink(t.Context(), client, profile, LinkIDs{ShortCode: "K7M4DR8XQB"}); !errors.Is(err, ErrShortLinkUnavailable) {
		t.Fatalf("unknown code = %v", err)
	}
}
