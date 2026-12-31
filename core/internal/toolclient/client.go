package toolclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

const maxResponseBytes = 1048576

// Client scopes every request to an immutable HTTPS API origin. A client never
// adopts an origin override from content, response metadata, or another profile.
type Client struct {
	origin     string
	http       *http.Client
	streamHTTP *http.Client
}

// NewClient uses normal verified TLS. roots may supply a fixture/private CA, but
// does not disable hostname/certificate verification or permit HTTP.
func NewClient(origin string, roots *x509.CertPool) (*Client, error) {
	if ValidateOrigin(origin) != nil {
		return nil, errors.New("invalid API origin")
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	t.ResponseHeaderTimeout = 15 * time.Second
	t.MaxResponseHeaderBytes = 16384
	noRedirect := func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }
	return &Client{
		origin:     origin,
		http:       &http.Client{Transport: t, Timeout: 20 * time.Second, CheckRedirect: noRedirect},
		streamHTTP: &http.Client{Transport: t, CheckRedirect: noRedirect},
	}, nil
}

// Do implements the generated client's HTTP interface with exact origin and
// bounded response enforcement. Errors never contain upstream text or URLs.
func (c *Client) Do(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme+"://"+r.URL.Host != c.origin || r.URL.User != nil || r.URL.RawQuery != "" || r.URL.Fragment != "" {
		return nil, errors.New("request origin mismatch")
	}
	res, e := c.http.Do(r)
	if e != nil {
		return nil, errors.New("API transport failed")
	}
	if res.ContentLength > maxResponseBytes {
		res.Body.Close()
		return nil, errors.New("API response too large")
	}
	res.Body = &limitedBody{body: res.Body, remaining: maxResponseBytes}
	return res, nil
}

type limitedBody struct {
	body      io.ReadCloser
	remaining int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		var one [1]byte
		n, e := b.body.Read(one[:])
		if n > 0 {
			return 0, errors.New("response too large")
		}
		return 0, e
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, e := b.body.Read(p)
	b.remaining -= int64(n)
	return n, e
}
func (b *limitedBody) Close() error { return b.body.Close() }

// RPCOptions keeps the generated clients bounded. Callers must also use Do.
func RPCOptions() []connect.ClientOption {
	return []connect.ClientOption{connect.WithReadMaxBytes(maxResponseBytes), connect.WithSendMaxBytes(maxResponseBytes)}
}
func (c *Client) Tools() syntrav1connect.ToolConnectionServiceClient {
	return syntrav1connect.NewToolConnectionServiceClient(c, c.origin, RPCOptions()...)
}

// Origin returns the immutable API origin for this client.
func (c *Client) Origin() string { return c.origin }

// Notifications returns a bounded unary client for NotificationService read RPCs.
func (c *Client) Notifications() syntrav1connect.NotificationServiceClient {
	return syntrav1connect.NewNotificationServiceClient(c, c.origin, RPCOptions()...)
}

// NotificationsStream returns a long-lived streaming client for WatchNotifications
// with origin checks and per-frame read limits (no total 20s request timeout).
func (c *Client) NotificationsStream() syntrav1connect.NotificationServiceClient {
	return syntrav1connect.NewNotificationServiceClient(&streamDoer{c: c}, c.origin, RPCOptions()...)
}

// Threads returns a bounded unary client for ThreadService read RPCs.
func (c *Client) Threads() syntrav1connect.ThreadServiceClient {
	return syntrav1connect.NewThreadServiceClient(c, c.origin, RPCOptions()...)
}

// CatchUp returns a bounded unary client for the read-only CatchUpService.
func (c *Client) CatchUp() syntrav1connect.CatchUpServiceClient {
	return syntrav1connect.NewCatchUpServiceClient(c, c.origin, RPCOptions()...)
}

// Workspaces returns a bounded unary client for WorkspaceService read RPCs.
func (c *Client) Workspaces() syntrav1connect.WorkspaceServiceClient {
	return syntrav1connect.NewWorkspaceServiceClient(c, c.origin, RPCOptions()...)
}

type streamDoer struct{ c *Client }

func (d *streamDoer) Do(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme+"://"+r.URL.Host != d.c.origin || r.URL.User != nil || r.URL.RawQuery != "" || r.URL.Fragment != "" {
		return nil, errors.New("request origin mismatch")
	}
	res, e := d.c.streamHTTP.Do(r)
	if e != nil {
		return nil, errors.New("API stream transport failed")
	}
	return res, nil
}
func SafeRPCError(e error) error {
	if e == nil {
		return nil
	}
	return fmt.Errorf("API request failed (%s)", connect.CodeOf(e))
}

// Preserve only a documented denial or a sanitized unauthenticated code for
// the caller to attach profile-specific guidance.
func safeConnectionRPCError(err error) error {
	if cap := actionable.CapabilityFromConnect(err); cap != v1.ToolCapability_TOOL_CAPABILITY_UNSPECIFIED {
		return actionable.DeniedCapability(cap)
	}
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		return connect.NewError(connect.CodeUnauthenticated, SafeRPCError(err))
	}
	return SafeRPCError(err)
}

func bearer[T any](r *connect.Request[T], token string) *connect.Request[T] {
	r.Header().Set("Authorization", "Bearer "+token)
	return r
}

// Identity validates the live connection against its retained account/metadata.
func (c *Client) Identity(ctx context.Context, p *Profile) (*v1.ToolConnection, error) {
	if p.Validate() != nil || p.Config.APIOrigin != c.origin || p.State != "active" {
		return nil, ErrProfile
	}
	r, e := c.Tools().GetIdentity(ctx, bearer(connect.NewRequest(&v1.GetIdentityRequest{}), p.Secret))
	if e != nil {
		return nil, safeConnectionRPCError(e)
	}
	if e = validateConnection(p, r.Msg.Connection, true); e != nil {
		return nil, e
	}
	return r.Msg.Connection, nil
}
func (c *Client) Disconnect(ctx context.Context, p *Profile) error {
	if p.Validate() != nil || p.Config.APIOrigin != c.origin || p.State != "active" {
		return ErrProfile
	}
	r, e := c.Tools().Disconnect(ctx, bearer(connect.NewRequest(&v1.DisconnectRequest{}), p.Secret))
	if e != nil {
		return safeConnectionRPCError(e)
	}
	q := r.Msg.Connection
	if q == nil || q.State != v1.ToolConnectionState_TOOL_CONNECTION_STATE_REVOKED || q.RevokedAt == nil || q.RevokedAt.CheckValid() != nil {
		return errors.New("invalid revocation metadata")
	}
	// Original issuance fields must still match; revocation is checked separately.
	clone := proto.Clone(q).(*v1.ToolConnection)
	clone.State = v1.ToolConnectionState_TOOL_CONNECTION_STATE_ACTIVE
	clone.RevokedAt = nil
	return validateConnection(p, clone, true)
}
func validateConnection(p *Profile, q *v1.ToolConnection, retained bool) error {
	if q == nil || !validUUID(q.Id) || q.OwnerUserId != p.AccountID || q.Label != p.Config.Label || !equalCaps(q.Capabilities, p.Config.Capabilities) || q.State != v1.ToolConnectionState_TOOL_CONNECTION_STATE_ACTIVE || q.RevokedAt != nil || q.CreatedAt == nil || q.ExpiresAt == nil || q.CreatedAt.CheckValid() != nil || q.ExpiresAt.CheckValid() != nil {
		return errors.New("issuance metadata mismatch; pending profile retained")
	}
	a, b := q.CreatedAt.AsTime(), q.ExpiresAt.AsTime()
	if b.Sub(a) != time.Duration(p.Config.LifetimeSeconds)*time.Second || !b.After(time.Now()) || a.After(time.Now().Add(time.Minute)) {
		return errors.New("invalid or expired issuance lifetime; pending profile retained")
	}
	if retained && (p.ConnectionID != q.Id || p.CreatedAt != a.Format(time.RFC3339Nano) || p.ExpiresAt != b.Format(time.RFC3339Nano)) {
		return errors.New("retained connection metadata mismatch")
	}
	return nil
}
func equalCaps(a, b []v1.ToolCapability) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
