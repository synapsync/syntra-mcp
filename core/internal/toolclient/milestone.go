package toolclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	ci "syntra.local/mcp/internal/contentintegrity"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

const milestoneMethod = "publish-milestone"

const milestoneCapability = v1.ToolCapability_TOOL_CAPABILITY_PUBLISH_MILESTONE

type MilestoneReceipt struct {
	WorkspaceID string `json:"workspaceId"`
	ThreadID    string `json:"threadId"`
	MilestoneID string `json:"milestoneId"`
	Link        string `json:"link,omitempty"`
}

// MilestoneAttemptError contains only local retry guidance and a sanitized
// cause. It can be shown in the host even if the operation deadline elapsed.
type MilestoneAttemptError struct {
	AttemptID string
	Cause     error
	Unknown   bool
	CanRetry  bool
	// Operation names the failed operation in messages: "publication" (default) or "update".
	Operation string
}

func (e *MilestoneAttemptError) noun() string {
	if e.Operation == "" {
		return "publication"
	}
	return e.Operation
}

func (e *MilestoneAttemptError) Error() string {
	if !e.Unknown {
		return fmt.Sprintf("milestone %s attempt %s: %v", e.noun(), e.AttemptID, e.Cause)
	}
	message := fmt.Sprintf("milestone %s outcome unknown (attempt %s): %s.", e.noun(), e.AttemptID, strings.TrimSuffix(e.Cause.Error(), "."))
	if e.CanRetry {
		return message + " Use retry with the same request ID, original profile and connection, and approval reviewed."
	}
	return message + " Check the thread in Syntra before making a new " + e.noun() + "."
}

func (e *MilestoneAttemptError) Unwrap() error { return e.Cause }

func decodeMilestoneInput(raw []byte, q *v1.PublishMilestoneFromToolRequest) error {
	var fields map[string]json.RawMessage
	if ci.DecodeStrictJSON(raw, q) != nil || json.Unmarshal(raw, &fields) != nil {
		return clientField("request", "requires valid milestone JSON with no unknown fields")
	}
	if _, present := fields["outboundApproval"]; present {
		return clientField("approval", "attest separately with reviewed")
	}
	return nil
}

func validMilestoneText(value string, max int, multiline, required bool) bool {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > max || (required && strings.TrimSpace(value) == "") {
		return false
	}
	for _, r := range value {
		if r == 0 || r == 127 || (r < 32 && !(multiline && strings.ContainsRune("\t\r\n", r))) {
			return false
		}
		if !multiline && (r == '\u0085' || r == '\u2028' || r == '\u2029') {
			return false
		}
	}
	return true
}

func validateMilestoneRequest(q *v1.PublishMilestoneFromToolRequest) error {
	if err := ValidateOperationApproval(milestoneMethod, q.GetOutboundApproval()); err != nil {
		return err
	}
	for _, field := range []struct{ name, value string }{
		{"workspaceId", q.WorkspaceId}, {"threadId", q.ThreadId}, {"requestId", q.RequestId},
	} {
		if err := clientID(field.name, field.value); err != nil {
			return err
		}
	}
	d := q.Definition
	if d == nil || len(q.ProtoReflect().GetUnknown()) != 0 || len(d.ProtoReflect().GetUnknown()) != 0 {
		return clientField("definition", "is required and must have only known fields")
	}
	if !validMilestoneText(d.Name, 120, false, true) {
		return clientField("definition.name", "must be one nonblank line of at most 120 characters")
	}
	if !validMilestoneText(d.Description, 1000, true, false) {
		return clientField("definition.description", "must be at most 1000 characters of plain text")
	}
	if d.Mode != v1.MilestoneMode_MILESTONE_MODE_SEQUENTIAL && d.Mode != v1.MilestoneMode_MILESTONE_MODE_FLEXIBLE {
		return clientField("definition.mode", "must be MILESTONE_MODE_SEQUENTIAL or MILESTONE_MODE_FLEXIBLE")
	}
	if len(d.StepLabels) < 1 || len(d.StepLabels) > 20 {
		return clientField("definition.stepLabels", "requires 1 to 20 steps in execution order")
	}
	for _, label := range d.StepLabels {
		if !validMilestoneText(label, 200, false, true) {
			return clientField("definition.stepLabels", "each step must be one nonblank line of at most 200 characters")
		}
	}
	return nil
}

func (a *App) PublishMilestone(ctx context.Context, q *v1.PublishMilestoneFromToolRequest) (*MilestoneReceipt, error) {
	q = proto.CloneOf(q)
	if err := validateMilestoneRequest(q); err != nil {
		return nil, err
	}
	request, err := jsonProto(q)
	if err != nil {
		return nil, ci.ErrWire
	}
	id := q.RequestId
	t := attempt{
		Origin: a.client.origin, Account: a.profile.AccountID, Connection: a.profile.ConnectionID,
		// Milestones carry the entire approved definition and need no authored base.
		Method: milestoneMethod, RequestID: id, Request: request, Expected: json.RawMessage("{}"),
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return nil, ErrProfile
	}
	previous, err := a.store.retained("attempt", id)
	if err == nil && !bytes.Equal(previous, raw) {
		var prior attempt
		if strictRecord(previous, attemptKeys, &prior) == nil && prior.Method == milestoneMethod && !a.originalConnection(prior) {
			return nil, milestoneConnectionMismatch(id)
		}
		return nil, actionable.New(actionable.RequestIDConflict)
	}
	retrying := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err = a.authorize(ctx, milestoneCapability); err != nil {
		if retrying {
			return nil, &MilestoneAttemptError{AttemptID: id, Cause: err, Unknown: true}
		}
		return nil, err
	}
	if err = a.store.retain("attempt", id, raw); err != nil {
		if errors.Is(err, errRetainedConflict) {
			return nil, actionable.New(actionable.RequestIDConflict)
		}
		return nil, err
	}
	return a.sendMilestone(ctx, q, retrying)
}

// RetryProfileError preserves the outcome when the profile was removed but the
// private journal still identifies the milestone attempt.
func (s *Store) RetryProfileError(id string, profileErr error) error {
	raw, err := s.retained("attempt", id)
	var t attempt
	if err == nil && strictRecord(raw, attemptKeys, &t) == nil && isMilestoneMethod(t.Method) && t.RequestID == id {
		return &MilestoneAttemptError{AttemptID: id, Cause: ProfileError(s.dir, profileErr), Unknown: true, Operation: operationFor(t.Method)}
	}
	return ProfileError(s.dir, profileErr)
}

func operationFor(method string) string {
	if isStepMethod(method) {
		return "update"
	}
	return ""
}

func (a *App) originalConnection(t attempt) bool {
	return t.Origin == a.client.origin && t.Origin == a.profile.Config.APIOrigin && t.Account == a.profile.AccountID && t.Connection == a.profile.ConnectionID
}

func milestoneConnectionMismatch(id string) *MilestoneAttemptError {
	return &MilestoneAttemptError{AttemptID: id, Cause: errors.New("the original profile and connection are required"), Unknown: true}
}

// RetryOutbound dispatches both kinds of retained writes. Authored-message
// retry keeps its existing approval policy and typed result.
func (a *App) RetryOutbound(ctx context.Context, id, approval string) (any, error) {
	if err := ValidateOutboundApproval(approval); err != nil {
		return nil, err
	}
	raw, err := a.store.retained("attempt", id)
	if err != nil {
		return nil, err
	}
	var t attempt
	if strictRecord(raw, attemptKeys, &t) != nil || t.RequestID != id {
		return nil, ErrProfile
	}
	if isStepMethod(t.Method) {
		if err = ValidateOperationApproval(t.Method, approval); err != nil {
			return nil, err
		}
		if !a.originalConnection(t) {
			return nil, &MilestoneAttemptError{AttemptID: id, Cause: errors.New("the original profile and connection are required"), Unknown: true, Operation: "update"}
		}
		return a.retryStep(ctx, t)
	}
	if t.Method != milestoneMethod {
		return a.Retry(ctx, id)
	}
	if err = ValidateOperationApproval(milestoneMethod, approval); err != nil {
		return nil, err
	}
	if !a.originalConnection(t) {
		return nil, milestoneConnectionMismatch(id)
	}
	q := &v1.PublishMilestoneFromToolRequest{}
	if t.BaseID != "" || string(t.Expected) != "{}" || ci.DecodeStrictJSON(t.Request, q) != nil || q.RequestId != id || validateMilestoneRequest(q) != nil {
		return nil, ErrProfile
	}
	if err = a.authorize(ctx, milestoneCapability); err != nil {
		return nil, &MilestoneAttemptError{AttemptID: id, Cause: err, Unknown: true}
	}
	if err = a.store.retain("attempt", id, raw); err != nil {
		return nil, &MilestoneAttemptError{AttemptID: id, Cause: err, Unknown: true}
	}
	return a.sendMilestone(ctx, q, true)
}

func milestoneRPCFailure(dir string, profile *Profile, err error) (cause error, uncertain bool) {
	if diagnostic := ConnectionError(dir, profile, err); IsConnectionDiagnostic(diagnostic) {
		return diagnostic, false
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnimplemented:
		return errors.New("this Syntra server version does not support milestone publication"), false
	case connect.CodePermissionDenied:
		return errors.New("the account does not have permission to publish a milestone in this thread"), false
	case connect.CodeNotFound, connect.CodeFailedPrecondition, connect.CodeResourceExhausted, connect.CodeInvalidArgument, connect.CodeAborted:
		return SafeRPCError(err), false
	default:
		return SafeRPCError(err), true
	}
}

func validMilestoneReceipt(q *v1.PublishMilestoneFromToolRequest, r *v1.PublishMilestoneFromToolResponse) bool {
	return r != nil && r.WorkspaceId == q.WorkspaceId && r.ThreadId == q.ThreadId &&
		validUUID(r.MilestoneId) && len(r.ProtoReflect().GetUnknown()) == 0
}

func (a *App) sendMilestone(ctx context.Context, q *v1.PublishMilestoneFromToolRequest, retrying bool) (*MilestoneReceipt, error) {
	id := q.RequestId
	var old *v1.PublishMilestoneFromToolResponse
	if raw, err := a.store.retained("result", id); err == nil {
		old = &v1.PublishMilestoneFromToolResponse{}
		if protojson.Unmarshal(raw, old) != nil || !validMilestoneReceipt(q, old) {
			return nil, ci.ErrIntegrity
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	client := syntrav1connect.NewMilestoneServiceClient(a.client, a.client.origin, RPCOptions()...)
	res, err := client.PublishMilestoneFromTool(ctx, bearer(connect.NewRequest(q), a.profile.Secret))
	if err != nil {
		cause, uncertain := milestoneRPCFailure(a.store.dir, a.profile, err)
		return nil, &MilestoneAttemptError{AttemptID: id, Cause: cause, Unknown: retrying || uncertain, CanRetry: uncertain}
	}
	r := res.Msg
	if !validMilestoneReceipt(q, r) || (old != nil && !proto.Equal(old, r)) {
		return nil, &MilestoneAttemptError{AttemptID: id, Cause: ci.ErrIntegrity, Unknown: true, CanRetry: true}
	}
	raw, err := jsonProto(r)
	if err != nil || a.store.retain("result", id, raw) != nil {
		return nil, &MilestoneAttemptError{AttemptID: id, Cause: errors.New("unable to retain the publication receipt"), Unknown: true, CanRetry: true}
	}
	receipt := &MilestoneReceipt{WorkspaceID: r.WorkspaceId, ThreadID: r.ThreadId, MilestoneID: r.MilestoneId}
	if threadURL, err := BuildLink(*a.profile, r.WorkspaceId, r.ThreadId, ""); err == nil {
		_, fragment, _ := strings.Cut(threadURL, "#")
		receipt.Link = a.profile.BrowserOrigin + "/?milestone=" + r.WorkspaceId + "/" + r.ThreadId + "/" + r.MilestoneId + "#" + fragment
	}
	return receipt, nil
}
