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
	"syntra.local/mcp/internal/toolwatch"
)

const sendMethod = "send"

// ErrLegacyAttempt rejects a retained two-step mutation from an earlier release.
var ErrLegacyAttempt = errors.New("this retained request was made by an earlier syntra release and cannot be retried; check the thread with syntra messages before sending again with a fresh requestId")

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
		if strings.TrimSpace(display.Content.ContextMarkdown) == "" {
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
	case sendMethod:
		req = &v1.SendContentRequest{}
	case "prepare", "link", "publish":
		// Written by a release that stored preparations; it is never resent.
		return nil, nil, nil, ErrLegacyAttempt
	default:
		return nil, nil, nil, ErrProfile
	}
	if ci.DecodeStrictJSON(t.Request, req) != nil {
		return nil, nil, nil, ErrProfile
	}
	// Expected is gated through the same frozen singular-message raw decoder.
	wrapper := append([]byte(`{"content":`), t.Expected...)
	wrapper = append(wrapper, '}')
	var p v1.SendContentRequest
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

// Publish sends the approved content and destination in one call. The exact
// request is retained first so an uncertain outcome can be retried.
func (a *App) Publish(ctx context.Context, in *v1.SendContentRequest) (*v1.AuthoredContentSnapshot, error) {
	return a.send(ctx, in, nil)
}

// SendReply reuses the thread just read to construct the CLI reply request.
func (a *App) SendReply(ctx context.Context, in *v1.SendContentRequest, thread *v1.Thread) (*v1.AuthoredContentSnapshot, error) {
	return a.send(ctx, in, thread)
}

func (a *App) send(ctx context.Context, in *v1.SendContentRequest, thread *v1.Thread) (*v1.AuthoredContentSnapshot, error) {
	if err := checkSendPlaceholders(in); err != nil {
		return nil, err
	}
	if in == nil || !validUUID(in.RequestId) {
		return nil, fmt.Errorf("%w: requestId must be a fresh canonical lowercase UUID at the top level", ci.ErrWire)
	}
	r := proto.Clone(in).(*v1.SendContentRequest)
	if len(r.GetContent().GetAttachments()) > ci.MaxMessageAttachments {
		return nil, clientField("attachments", "at most 6 files per message")
	}
	if r.GetContent() != nil && r.Content.ExistingThreadId == nil && !ci.ValidThreadTitle(r.Content.Title) {
		return nil, clientField("content.title", "must be one nonblank line of at most 60 characters")
	}
	if e := clientContent("content", r.Content, a.profile.AccountID); e != nil {
		return nil, e
	}
	if r.Content.ExistingThreadId != nil {
		if e := clientRevision("expectedThreadRevision", r.GetExpectedThreadRevision()); e != nil {
			return nil, e
		}
	}
	if e := fillDigest(r.Content, &r.ExpectedContentDigest); e != nil {
		return nil, e
	}
	if e := ci.ValidateSend(r, a.profile.AccountID); e != nil {
		return nil, e
	}
	if !ci.IsCurrentFormat(r.Content.FormatVersion) {
		return nil, actionable.New(actionable.LegacyContentFormat)
	}
	if !ci.LinkedDestination(r.Content.Destination) {
		return nil, actionable.New(actionable.RecipientNotLinked)
	}
	if (r.Content.ReplyToMessageId != nil || r.Content.ReplyToMilestoneId != nil) && !r.Content.Destination.GetReplyAll() {
		return nil, actionable.New(actionable.ReplyAllRequired)
	}
	if r.Content.ExistingThreadId != nil && slices.Contains(a.profile.Config.Capabilities, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH) {
		if err := a.preflightReply(ctx, r, thread); err != nil {
			return nil, err
		}
	}
	return a.executeNew(ctx, r, r.Content, r.RequestId)
}

func (a *App) executeNew(ctx context.Context, req proto.Message, c *v1.AuthoredContent, id string) (*v1.AuthoredContentSnapshot, error) {
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH); e != nil {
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
	t := attempt{a.client.origin, a.profile.AccountID, a.profile.ConnectionID, sendMethod, id, q, expected, ""}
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
	if e = a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH); e != nil {
		return nil, e
	}
	r, ok := req.(*v1.SendContentRequest)
	if !ok || t.BaseID != "" || ci.ValidateSend(r, a.profile.AccountID) != nil || !proto.Equal(r.Content, c) {
		return nil, ci.ErrIntegrity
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
	res, e := a.content().SendContent(ctx, bearer(connect.NewRequest(r), a.profile.Secret))
	if e != nil {
		return nil, a.authoredRPCError(e)
	}
	s := res.Msg.Snapshot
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
	a.recordWatchedSent(ctx, s)
	return proto.Clone(s).(*v1.AuthoredContentSnapshot), nil
}

// recordWatchedSent persists local watch metadata for the published thread on
// a best-effort basis so a local watch.db error never fails a published send.
func (a *App) recordWatchedSent(ctx context.Context, s *v1.AuthoredContentSnapshot) {
	if a == nil || a.store == nil || s == nil || s.Content == nil || s.Receipt == nil {
		return
	}
	wsID := s.Content.WorkspaceId
	threadID := s.Receipt.ThreadId
	if wsID == "" || threadID == "" {
		return
	}
	ws, err := toolwatch.Open(a.store.dir)
	if err != nil {
		return
	}
	defer ws.Close()
	local := toolwatch.DetectContext("", "", "")
	_ = ws.RecordSent(ctx, toolwatch.RecordSentInput{
		WorkspaceID: wsID,
		ThreadID:    threadID,
		ThreadTitle: s.Content.Title,
		MessageID:   s.GetPublishedMessageId(),
		Harness:     local.Harness,
		SessionID:   local.SessionID,
		Cwd:         local.Cwd,
		Model:       local.Model,
	})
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
	current := record.GetPublishedMessage()
	if current == nil || current.Id != r.GetPublishedMessageId() || current.WorkspaceId != r.WorkspaceId || current.ThreadId != r.ThreadId {
		return nil, ci.ErrIntegrity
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
	if s.GetPublishedMessageId() != r.GetPublishedMessageId() {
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
