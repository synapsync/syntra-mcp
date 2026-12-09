package toolclient

import (
	"bytes"
	"encoding/base64"

	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
	ci "syntra.local/mcp/internal/contentintegrity"
)

func revision(s string) bool {
	b, e := base64.RawURLEncoding.DecodeString(s)
	return e == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == s
}
func reportedEqual(a, b *v1.ClientReportedProvenance) bool {
	if a != nil && a.Provider == nil && a.Model == nil && a.Tool == nil && a.Run == nil {
		a = nil
	}
	if b != nil && b.Provider == nil && b.Model == nil && b.Tool == nil && b.Run == nil {
		b = nil
	}
	return proto.Equal(a, b)
}
func snapshotShape(s *v1.AuthoredContentSnapshot) error {
	if s == nil || s.Receipt == nil || s.Content == nil || !revision(s.ThreadRevision) {
		return ci.ErrIntegrity
	}
	r := s.Receipt
	if len(s.ProtoReflect().GetUnknown()) != 0 || len(r.ProtoReflect().GetUnknown()) != 0 || r.RecordedAt != nil && len(r.RecordedAt.ProtoReflect().GetUnknown()) != 0 {
		return ci.ErrIntegrity
	}
	h, e := digest(s.Content)
	if e != nil || !bytes.Equal(h, r.ContentDigest) || r.OwnerUserId != s.Content.ExpectedAuthorUserId || !validUUID(r.RequestId) || !validUUID(r.ThreadId) || r.RecordedAt == nil || r.RecordedAt.CheckValid() != nil {
		return ci.ErrIntegrity
	}
	if r.IntegrityOrigin != v1.ContentIntegrityOrigin_CONTENT_INTEGRITY_ORIGIN_CLIENT_EXPECTED {
		return ci.ErrIntegrity
	}
	if r.ConnectionId != nil && !validUUID(*r.ConnectionId) {
		return ci.ErrIntegrity
	}
	if s.Content.ExistingThreadId != nil && *s.Content.ExistingThreadId != r.ThreadId {
		return ci.ErrIntegrity
	}
	check := &v1.SendContentRequest{Content: s.Content, ExpectedContentDigest: r.ContentDigest, RequestId: r.RequestId, ClientReported: r.ClientReported}
	if s.Content.ExistingThreadId != nil {
		check.ExpectedThreadRevision = &s.ThreadRevision
	}
	if ci.ValidateSend(check, r.OwnerUserId) != nil {
		return ci.ErrIntegrity
	}
	if !validUUID(s.PublishedMessageId) || r.MessageId != s.PublishedMessageId || !ci.LinkedDestination(s.Content.Destination) {
		return ci.ErrIntegrity
	}
	return nil
}
func (a *App) checkResult(t *attempt, req proto.Message, c *v1.AuthoredContent, s *v1.AuthoredContentSnapshot) error {
	if snapshotShape(s) != nil || !proto.Equal(c, s.Content) || s.Receipt.OwnerUserId != t.Account || s.Receipt.ConnectionId == nil || *s.Receipt.ConnectionId != t.Connection || s.Receipt.RequestId != t.RequestID {
		return ci.ErrIntegrity
	}
	r, ok := req.(*v1.SendContentRequest)
	if !ok || r.RequestId != t.RequestID || ci.ValidateSend(r, t.Account) != nil || !proto.Equal(r.Content, c) || s.GetPublishedMessageId() == "" {
		return ci.ErrIntegrity
	}
	if r.ExpectedThreadRevision != nil && s.ThreadRevision == *r.ExpectedThreadRevision {
		return ci.ErrIntegrity
	}
	if !reportedEqual(r.ClientReported, s.Receipt.ClientReported) {
		return ci.ErrIntegrity
	}
	return nil
}
