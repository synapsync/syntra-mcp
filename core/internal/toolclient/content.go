package toolclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "syntra.local/mcp/gen/syntra/v1"
	ci "syntra.local/mcp/internal/contentintegrity"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

type attempt struct {
	Origin     string          `json:"origin"`
	Account    string          `json:"account"`
	Connection string          `json:"connection"`
	Method     string          `json:"method"`
	RequestID  string          `json:"requestId"`
	Request    json.RawMessage `json:"request"`
	Expected   json.RawMessage `json:"expected"`
	BaseID     string          `json:"baseId"`
}

var attemptKeys = []string{"origin", "account", "connection", "method", "requestId", "request", "expected", "baseId"}

// SnapshotOutput is the CLI/MCP rendering of a verified snapshot. Recipients lists every recipient of the
// referenced message, with each person's departed flag and receipt times, when the server record carries them.
type SnapshotOutput struct {
	Verification string          `json:"verification"`
	Record       json.RawMessage `json:"record"`
	Recipients   json.RawMessage `json:"recipients,omitempty"`
}

// MarshalPublicResult omits legacy title bytes from user-visible output. The
// verified original remains available for local integrity checks and retries.
func MarshalPublicResult(m proto.Message) ([]byte, error) {
	if snapshot, ok := m.(*v1.AuthoredContentSnapshot); ok && snapshot.GetContent() != nil && snapshot.Content.Summary != "" {
		display := proto.Clone(snapshot).(*v1.AuthoredContentSnapshot)
		if display.GetPreparedMessage() != nil && strings.TrimSpace(display.Content.ContextMarkdown) == "" {
			display.Content.ContextMarkdown = display.Content.Summary
		}
		display.Content.Summary = ""
		m = display
	}
	return protojson.Marshal(m)
}

// Output renders a verified snapshot or server record plus the full recipient set.
func (s *VerifiedSnapshot) Output() (*SnapshotOutput, error) {
	var raw []byte
	var e error
	if s.Snapshot != nil {
		raw, e = marshalAttachmentRead(s.Snapshot)
	} else {
		raw, e = marshalAttachmentRead(s.Record)
	}
	if e != nil {
		return nil, e
	}
	out := &SnapshotOutput{Verification: s.Verification, Record: raw}
	var recipients []*v1.MessageRecipient
	if s.Record != nil {
		if m := s.Record.GetPublishedMessage(); m != nil {
			recipients = m.Recipients
		} else if m := s.Record.GetCurrentPreparedMessage(); m != nil {
			recipients = m.Recipients
		}
	}
	if len(recipients) > 0 {
		list := make([]json.RawMessage, 0, len(recipients))
		for _, r := range recipients {
			item, e := protojson.Marshal(r)
			if e != nil {
				return nil, e
			}
			list = append(list, item)
		}
		if out.Recipients, e = json.Marshal(list); e != nil {
			return nil, e
		}
	}
	return out, nil
}

type VerifiedSnapshot struct {
	Verification string                         `json:"verification"`
	Snapshot     *v1.AuthoredContentSnapshot    `json:"-"`
	Record       *v1.GetContentSnapshotResponse `json:"-"`
}

func (a *App) loadAttempt(id string) (*attempt, proto.Message, *v1.AuthoredContent, error) {
	raw, e := a.store.retained("attempt", id)
	if e != nil {
		return nil, nil, nil, e
	}
	var t attempt
	if strictRecord(raw, attemptKeys, &t) != nil || t.RequestID != id || t.Origin != a.client.origin || t.Account != a.profile.AccountID || t.Connection != a.profile.ConnectionID {
		return nil, nil, nil, ErrProfile
	}
	var req proto.Message
	switch t.Method {
	case "prepare":
		req = &v1.PrepareContentRequest{}
	case "link":
		req = &v1.LinkContentRequest{}
	case "publish":
		req = &v1.PublishContentRequest{}
	default:
		return nil, nil, nil, ErrProfile
	}
	if ci.DecodeStrictJSON(t.Request, req) != nil {
		return nil, nil, nil, ErrProfile
	}
	// Expected is gated through the same frozen singular-message raw decoder.
	wrapper := append([]byte(`{"content":`), t.Expected...)
	wrapper = append(wrapper, '}')
	var p v1.PrepareContentRequest
	if ci.DecodeStrictJSON(wrapper, &p) != nil {
		return nil, nil, nil, ErrProfile
	}
	return &t, req, p.Content, nil
}
func (a *App) retainedResult(id string) (*v1.AuthoredContentSnapshot, error) {
	t, req, c, e := a.loadAttempt(id)
	if e != nil {
		return nil, e
	}
	raw, e := a.store.retained("result", id)
	if e != nil {
		return nil, e
	}
	s := &v1.AuthoredContentSnapshot{}
	if protojson.Unmarshal(raw, s) != nil {
		return nil, ci.ErrIntegrity
	}
	if e = a.checkResult(t, req, c, s); e != nil {
		return nil, e
	}
	return s, nil
}
func (a *App) base(id string) (*v1.AuthoredContentSnapshot, error) {
	if !validUUID(id) {
		return nil, errors.New("a retained verified base request ID is required")
	}
	return a.retainedResult(id)
}

// Prepare permits new private content; replacement requires an exact retained
// base. No name lookup, invitations, publication or lifecycle action is implicit.
func (a *App) Prepare(ctx context.Context, in *v1.PrepareContentRequest, baseID string) (*v1.AuthoredContentSnapshot, error) {
	return a.prepare(ctx, in, baseID, nil)
}

// PrepareReply reuses the thread just read to construct the CLI reply request.
func (a *App) PrepareReply(ctx context.Context, in *v1.PrepareContentRequest, thread *v1.Thread) (*v1.AuthoredContentSnapshot, error) {
	return a.prepare(ctx, in, "", thread)
}

func (a *App) prepare(ctx context.Context, in *v1.PrepareContentRequest, baseID string, thread *v1.Thread) (*v1.AuthoredContentSnapshot, error) {
	if err := checkPreparePlaceholders(in); err != nil {
		return nil, err
	}
	if in == nil || !validUUID(in.RequestId) {
		return nil, fmt.Errorf("%w: requestId must be a fresh canonical lowercase UUID at the top level", ci.ErrWire)
	}
	r := proto.Clone(in).(*v1.PrepareContentRequest)
	if len(r.GetContent().GetAttachments()) > ci.MaxMessageAttachments {
		return nil, clientField("attachments", "at most 4 files per message")
	}
	if r.GetContent() != nil && r.Update == nil && r.Content.ExistingThreadId == nil && !ci.ValidThreadTitle(r.Content.Title) {
		return nil, clientField("content.title", "must be one nonblank line of at most 60 characters")
	}
	if e := clientContent("content", r.Content, a.profile.AccountID); e != nil {
		return nil, e
	}
	if r.Update != nil {
		if e := clientExpectation("update", r.Update); e != nil {
			return nil, e
		}
	} else if r.Content.ExistingThreadId != nil {
		if e := clientRevision("expectedThreadRevision", r.GetExpectedThreadRevision()); e != nil {
			return nil, e
		}
	}
	if e := fillDigest(r.Content, &r.ExpectedContentDigest); e != nil {
		return nil, e
	}
	if e := ci.ValidatePrepare(r, a.profile.AccountID); e != nil {
		if strings.Contains(e.Error(), "expectedThreadRevision") {
			return nil, fmt.Errorf("%w: expectedThreadRevision must be the opaque revision printed by syntra thread; copy it exactly at the top level beside content", ci.ErrWire)
		}
		return nil, e
	}
	if r.Update == nil && r.Content.ReplyToMessageId != nil && !r.Content.Destination.GetReplyAll() {
		return nil, actionable.New(actionable.ReplyAllRequired)
	}
	if r.Update != nil {
		var e error
		var base *v1.AuthoredContentSnapshot
		if baseID == "" {
			base, e = a.legacyPrepareBase(ctx, r, true)
		} else {
			base, e = a.base(baseID)
		}
		if e != nil {
			return nil, e
		}
		if e = a.validateReplacement(r, base); e != nil {
			return nil, e
		}
	} else if baseID != "" {
		return nil, ci.ErrWire
	}
	if r.Content.ExistingThreadId != nil && slices.Contains(a.profile.Config.Capabilities, methodCap("prepare")) {
		if err := a.preflightReply(ctx, r, thread); err != nil {
			return nil, err
		}
	}
	return a.executeNew(ctx, "prepare", r, r.Content, r.RequestId, baseID)
}

// Recover only the caller's current legacy private preparation. Store the
// verified original separately from the replacement so retries can revalidate
// the exact transformation even after the private object changes revision.
func (a *App) legacyPrepareBase(ctx context.Context, r *v1.PrepareContentRequest, fetch bool) (*v1.AuthoredContentSnapshot, error) {
	raw, err := a.store.retained("legacy-base", r.RequestId)
	if err == nil {
		var base v1.AuthoredContentSnapshot
		if protojson.Unmarshal(raw, &base) != nil || snapshotShape(&base) != nil ||
			base.GetContent().GetFormatVersion() >= ci.CurrentFormat || base.GetPreparedMessage() == nil {
			return nil, ci.ErrIntegrity
		}
		return &base, nil
	}
	if !fetch || !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	update := r.Update
	verified, err := a.Snapshot(ctx, &v1.GetContentSnapshotRequest{
		WorkspaceId: r.Content.WorkspaceId,
		ThreadId:    update.ThreadId,
		Record: &v1.GetContentSnapshotRequest_PreparedMessage{PreparedMessage: &v1.PrivateContentRevision{
			PreparedMessageId: update.PreparedMessageId,
			Revision:          update.ExpectedPreparedMessageRevision,
		}},
	}, "")
	if err != nil {
		return nil, err
	}
	base := verified.Snapshot
	if base == nil || base.GetContent().GetFormatVersion() >= ci.CurrentFormat {
		return nil, clientField("base", "is required for a preparation already in the current format")
	}
	if verified.Record.GetThread().GetRevision() != update.ExpectedThreadRevision ||
		verified.Record.GetCurrentPreparedMessage().GetRevision() != update.ExpectedPreparedMessageRevision {
		return nil, actionable.New(actionable.StalePreparedMessageRevision)
	}
	if err = a.validateReplacement(r, base); err != nil {
		return nil, err
	}
	raw, err = jsonProto(base)
	if err != nil {
		return nil, err
	}
	if err = a.store.retain("legacy-base", r.RequestId, raw); err != nil {
		return nil, err
	}
	return base, nil
}

func (a *App) validateReplacement(r *v1.PrepareContentRequest, base *v1.AuthoredContentSnapshot) error {
	if r.GetContent() == nil || r.GetUpdate() == nil {
		return ci.ErrWire
	}
	expected, err := expectation(base)
	if err != nil {
		return ci.ErrIntegrity
	}
	if base.Content.FormatVersion < ci.CurrentFormat && ci.IsCurrentFormat(r.Content.FormatVersion) {
		// The signed preparation's historical thread token can predate other
		// replies. The service checks the caller's current token transactionally.
		expected.ExpectedThreadRevision = r.Update.ExpectedThreadRevision
	}
	if !proto.Equal(expected, r.Update) {
		return ci.ErrIntegrity
	}
	if base.Content.ExistingThreadId == nil && base.Content.Title != r.Content.Title && !ci.ValidThreadTitle(r.Content.Title) {
		return clientField("content.title", "must be one nonblank line of at most 60 characters")
	}
	if err = ci.ValidatePrepareUpdate(r, base.Content, a.profile.AccountID); err != nil {
		return preparedValidationError(err)
	}
	return nil
}

func (a *App) Link(ctx context.Context, in *v1.LinkContentRequest, baseID string) (*v1.AuthoredContentSnapshot, error) {
	if in == nil || !validUUID(in.RequestId) {
		return nil, clientField("requestId", "must be a fresh canonical lowercase UUID at the top level")
	}
	r := proto.Clone(in).(*v1.LinkContentRequest)
	if e := clientExpectation("current", r.Current); e != nil {
		return nil, e
	}
	if e := clientContent("linkedContent", r.LinkedContent, a.profile.AccountID); e != nil {
		return nil, e
	}
	s, e := a.base(baseID)
	if e != nil {
		return nil, e
	}
	if e = fillDigest(r.LinkedContent, &r.ExpectedContentDigest); e != nil {
		return nil, e
	}
	x, e := expectation(s)
	if e != nil || !proto.Equal(x, r.Current) {
		return nil, ci.ErrIntegrity
	}
	if e = ci.ValidateLink(r, s.Content, a.profile.AccountID); e != nil {
		return nil, preparedValidationError(e)
	}
	return a.executeNew(ctx, "link", r, r.LinkedContent, r.RequestId, baseID)
}
func (a *App) Publish(ctx context.Context, in *v1.PublishContentRequest, baseID string) (*v1.AuthoredContentSnapshot, error) {
	if in == nil || !validUUID(in.RequestId) {
		return nil, clientField("requestId", "must be a fresh canonical lowercase UUID at the top level")
	}
	r := proto.Clone(in).(*v1.PublishContentRequest)
	if e := clientID("workspaceId", r.WorkspaceId); e != nil {
		return nil, e
	}
	if e := clientID("expectedAuthorUserId", r.ExpectedAuthorUserId); e != nil {
		return nil, e
	}
	if r.ExpectedAuthorUserId != a.profile.AccountID {
		return nil, fmt.Errorf("%w: expectedAuthorUserId must equal syntra identity", ci.ErrIntegrity)
	}
	if e := clientExpectation("current", r.Current); e != nil {
		return nil, e
	}
	s, e := a.base(baseID)
	if e != nil {
		return nil, e
	}
	x, e := expectation(s)
	if e != nil || !proto.Equal(x, r.Current) || ci.ValidatePublishBinding(r, s.Content, a.profile.AccountID) != nil {
		return nil, ci.ErrIntegrity
	}
	if !ci.IsCurrentFormat(s.Content.FormatVersion) {
		return nil, actionable.New(actionable.LegacyContentFormat)
	}
	if !ci.LinkedDestination(s.Content.Destination) {
		return nil, actionable.New(actionable.RecipientNotLinked)
	}
	return a.executeNew(ctx, "publish", r, s.Content, r.RequestId, baseID)
}
func (a *App) executeNew(ctx context.Context, method string, req proto.Message, c *v1.AuthoredContent, id, baseID string) (*v1.AuthoredContentSnapshot, error) {
	if e := a.authorize(ctx, methodCap(method)); e != nil {
		return nil, e
	}
	q, e := jsonProto(req)
	if e != nil {
		return nil, e
	}
	expected, e := jsonProto(c)
	if e != nil {
		return nil, e
	}
	t := attempt{a.client.origin, a.profile.AccountID, a.profile.ConnectionID, method, id, q, expected, baseID}
	raw, e := json.Marshal(t)
	if e != nil {
		return nil, e
	}
	if e = a.store.retain("attempt", id, raw); e != nil {
		if errors.Is(e, errRetainedConflict) {
			return nil, actionable.New(actionable.RequestIDConflict)
		}
		return nil, e
	}
	result, err := a.Retry(ctx, id)
	if err != nil {
		if IsConnectionDiagnostic(err) {
			return nil, err
		}
		var reason *actionable.Error
		if errors.As(err, &reason) {
			return nil, fmt.Errorf("%w (retained request %s)", err, id)
		}
		return nil, fmt.Errorf("retained request %s: %w", id, err)
	}
	return result, nil
}
func methodCap(method string) v1.ToolCapability {
	if method == "publish" {
		return v1.ToolCapability_TOOL_CAPABILITY_PUBLISH
	}
	return v1.ToolCapability_TOOL_CAPABILITY_PREPARE
}

// Retry always sends the original request, even after an observed result, to
// recheck current authorization/closed state before disclosing retained content.
func (a *App) Retry(ctx context.Context, id string) (*v1.AuthoredContentSnapshot, error) {
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_READ); e != nil {
		return nil, e
	}
	t, req, c, e := a.loadAttempt(id)
	if e != nil {
		return nil, e
	}
	if e = a.authorize(ctx, methodCap(t.Method)); e != nil {
		return nil, e
	}
	// Re-validate retained base and transformations before any mutation.
	if t.BaseID != "" {
		prior, e := a.base(t.BaseID)
		if e != nil {
			return nil, e
		}
		x, e := expectation(prior)
		if e != nil {
			return nil, e
		}
		switch r := req.(type) {
		case *v1.PrepareContentRequest:
			if err := a.validateReplacement(r, prior); err != nil {
				return nil, err
			}
		case *v1.LinkContentRequest:
			if !proto.Equal(x, r.Current) || ci.ValidateLink(r, prior.Content, a.profile.AccountID) != nil {
				return nil, ci.ErrIntegrity
			}
		case *v1.PublishContentRequest:
			if !proto.Equal(x, r.Current) || !proto.Equal(c, prior.Content) || ci.ValidatePublish(r, c, a.profile.AccountID) != nil {
				return nil, ci.ErrIntegrity
			}
		}
	} else if t.Method != "prepare" {
		return nil, ci.ErrIntegrity
	}
	if r, ok := req.(*v1.PrepareContentRequest); ok {
		if ci.ValidatePrepare(r, a.profile.AccountID) != nil || !proto.Equal(r.Content, c) {
			return nil, ci.ErrIntegrity
		}
		if t.BaseID == "" && r.Update != nil {
			prior, err := a.legacyPrepareBase(ctx, r, false)
			if err != nil {
				return nil, err
			}
			if err := a.validateReplacement(r, prior); err != nil {
				return nil, err
			}
		}
	}
	var old *v1.AuthoredContentSnapshot
	raw, e := a.store.retained("result", id)
	if e == nil {
		old = &v1.AuthoredContentSnapshot{}
		if protojson.Unmarshal(raw, old) != nil || a.checkResult(t, req, c, old) != nil {
			return nil, ci.ErrIntegrity
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	var s *v1.AuthoredContentSnapshot
	switch r := req.(type) {
	case *v1.PrepareContentRequest:
		res, e := a.content().PrepareContent(ctx, bearer(connect.NewRequest(r), a.profile.Secret))
		if e != nil {
			return nil, a.authoredRPCError(e)
		}
		s = res.Msg.Snapshot
	case *v1.LinkContentRequest:
		res, e := a.content().LinkContent(ctx, bearer(connect.NewRequest(r), a.profile.Secret))
		if e != nil {
			return nil, a.authoredRPCError(e)
		}
		s = res.Msg.Snapshot
	case *v1.PublishContentRequest:
		res, e := a.content().PublishContent(ctx, bearer(connect.NewRequest(r), a.profile.Secret))
		if e != nil {
			return nil, a.authoredRPCError(e)
		}
		s = res.Msg.Snapshot
	}
	if a.checkResult(t, req, c, s) != nil || old != nil && !proto.Equal(old, s) {
		return nil, ci.ErrIntegrity
	}
	raw, e = jsonProto(s)
	if e != nil {
		return nil, e
	}
	if e = a.store.retain("result", id, raw); e != nil {
		return nil, e
	}
	return proto.Clone(s).(*v1.AuthoredContentSnapshot), nil
}
func (a *App) Snapshot(ctx context.Context, r *v1.GetContentSnapshotRequest, anchorID string) (*VerifiedSnapshot, error) {
	if ci.ValidateSnapshotRequest(r) != nil {
		return nil, ci.ErrWire
	}
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_READ); e != nil {
		return nil, e
	}
	var local *v1.AuthoredContentSnapshot
	var e error
	if anchorID != "" {
		local, e = a.base(anchorID)
		if e != nil {
			return nil, e
		}
	}
	res, e := a.content().GetContentSnapshot(ctx, bearer(connect.NewRequest(r), a.profile.Secret))
	if e != nil {
		return nil, a.authoredRPCError(e)
	}

	record := res.Msg
	if record.Thread == nil || record.Thread.Id != r.ThreadId || record.Thread.WorkspaceId != r.WorkspaceId {
		return nil, ci.ErrIntegrity
	}
	if d := r.GetPreparedMessage(); d != nil {
		current := record.GetCurrentPreparedMessage()
		if current == nil || current.Id != d.PreparedMessageId || current.WorkspaceId != r.WorkspaceId || current.ThreadId != r.ThreadId || current.AuthorUserId != a.profile.AccountID {
			return nil, ci.ErrIntegrity
		}
		if record.Authored == nil && current.Revision != d.Revision {
			return nil, ci.ErrIntegrity
		}
	} else {
		current := record.GetPublishedMessage()
		if current == nil || current.Id != r.GetPublishedMessageId() || current.WorkspaceId != r.WorkspaceId || current.ThreadId != r.ThreadId {
			return nil, ci.ErrIntegrity
		}
	}
	if record.Authored == nil {
		if local != nil {
			return nil, ci.ErrIntegrity
		}
		return &VerifiedSnapshot{Verification: "server-record", Record: record}, nil
	}
	s := res.Msg.GetAuthored()
	if snapshotShape(s) != nil || s.Content.WorkspaceId != r.WorkspaceId || s.Receipt.ThreadId != r.ThreadId {
		return nil, ci.ErrIntegrity
	}
	if d := r.GetPreparedMessage(); d != nil {
		if !proto.Equal(d, s.GetPreparedMessage()) || s.Content.ExpectedAuthorUserId != a.profile.AccountID {
			return nil, ci.ErrIntegrity
		}
	} else if s.GetPublishedMessageId() != r.GetPublishedMessageId() {
		return nil, ci.ErrIntegrity
	}
	mode := "receipt-consistency-only"
	if local != nil {
		if !proto.Equal(local, s) {
			return nil, ci.ErrIntegrity
		}
		mode = "retained-client-expectation"
	}
	return &VerifiedSnapshot{Verification: mode, Snapshot: s, Record: record}, nil
}

func (a *App) authoredRPCError(err error) error {
	mapped := ConnectionError(a.store.dir, a.profile, err)
	if IsConnectionDiagnostic(mapped) {
		return mapped
	}
	return safeAuthoredRPCError(err)
}

func safeAuthoredRPCError(err error) error {
	if public := actionable.FromConnect(err); public != nil {
		return public
	}
	return SafeRPCError(err)
}

func preparedValidationError(err error) error {
	var reason *actionable.Error
	if errors.As(err, &reason) {
		return reason
	}
	return ci.ErrIntegrity
}

// Discard deletes the owner's own unsent private preparation (the initial one also removes its
// pending thread). Both exact revisions bind and the requestId makes an exact retry return the
// original outcome, so nothing needs retaining locally. It never publishes.
func (a *App) Discard(ctx context.Context, in *v1.DiscardContentRequest) (*v1.DiscardContentResponse, error) {
	if in == nil {
		return nil, clientField("request", "is required")
	}
	if e := ValidateLocalContentRequest(in, ""); e != nil {
		return nil, e
	}
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_PREPARE); e != nil {
		return nil, e
	}
	res, e := a.content().DiscardContent(ctx, bearer(connect.NewRequest(proto.Clone(in).(*v1.DiscardContentRequest)), a.profile.Secret))
	if e != nil {
		return nil, a.authoredRPCError(e)
	}
	return res.Msg, nil
}
