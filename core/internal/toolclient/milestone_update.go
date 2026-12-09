package toolclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	ci "syntra.local/mcp/internal/contentintegrity"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

// Milestone updates reuse the publish-milestone capability and the same private
// retry journal as publication; only the journal method differs.
const (
	completeStepMethod = "complete-milestone-step"
	reopenStepMethod   = "reopen-milestone-step"
)

const MilestoneUpdateApprovalInstructions = "Show the user the exact workspace, thread, milestone, step and, for a reopening, every step that will be reopened (a sequential milestone also reopens the later completed steps) plus the reason, in this conversation. Wait for explicit approval of that exact change; use reviewed only after that approval, or skip-review only if the user explicitly asks to send without reviewing. Any change requires fresh approval and a new request ID. If the milestone changed, read it again with milestones and ask again."

var ErrMilestoneUpdateReview = errors.New("milestone updates require approval reviewed (or skip-review only if the human explicitly asked to send without reviewing). " + MilestoneUpdateApprovalInstructions)

func isStepMethod(method string) bool {
	return method == completeStepMethod || method == reopenStepMethod
}

// MilestoneStepReceipt is the minimal confirmation of an applied step change.
type MilestoneStepReceipt struct {
	WorkspaceID string `json:"workspaceId"`
	ThreadID    string `json:"threadId"`
	MilestoneID string `json:"milestoneId"`
	StepID      string `json:"stepId"`
	Link        string `json:"link,omitempty"`
}

// ValidateMilestoneListInput checks the identity-independent read arguments.
func ValidateMilestoneListInput(workspace, thread string) error {
	if err := clientID("workspaceId", workspace); err != nil {
		return err
	}
	return clientID("threadId", thread)
}

func validateStepRequest(workspace, thread, milestone, step, requestID string) error {
	for _, field := range []struct{ name, value string }{
		{"workspaceId", workspace}, {"threadId", thread}, {"milestoneId", milestone}, {"stepId", step}, {"requestId", requestID},
	} {
		if err := clientID(field.name, field.value); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCompleteStepRequest checks every local property before a profile loads.
func ValidateCompleteStepRequest(q *v1.CompleteMilestoneStepFromToolRequest) error {
	if q == nil || len(q.ProtoReflect().GetUnknown()) != 0 {
		return clientField("request", "is required and must have only known fields")
	}
	if err := ValidateOperationApproval(completeStepMethod, q.OutboundApproval); err != nil {
		return err
	}
	if err := validateStepRequest(q.WorkspaceId, q.ThreadId, q.MilestoneId, q.StepId, q.RequestId); err != nil {
		return err
	}
	return clientRevision("expectedStepRevision", q.ExpectedStepRevision)
}

// ValidateReopenStepRequest checks every local property before a profile loads.
func ValidateReopenStepRequest(q *v1.ReopenMilestoneStepFromToolRequest) error {
	if q == nil || len(q.ProtoReflect().GetUnknown()) != 0 {
		return clientField("request", "is required and must have only known fields")
	}
	if err := ValidateOperationApproval(reopenStepMethod, q.OutboundApproval); err != nil {
		return err
	}
	if err := validateStepRequest(q.WorkspaceId, q.ThreadId, q.MilestoneId, q.StepId, q.RequestId); err != nil {
		return err
	}
	if err := clientRevision("expectedMilestoneRevision", q.ExpectedMilestoneRevision); err != nil {
		return err
	}
	if !validMilestoneText(q.Reason, 1000, true, true) {
		return clientField("reason", "is required: nonblank plain text of at most 1000 characters")
	}
	return nil
}

// Milestones reads the tool-safe projection of one thread's milestones. It
// never marks anything read or reviewed.
func (a *App) Milestones(ctx context.Context, workspace, thread string) (*v1.ToolThreadMilestones, error) {
	if err := ValidateMilestoneListInput(workspace, thread); err != nil {
		return nil, err
	}
	if err := a.authorize(ctx, milestoneCapability); err != nil {
		return nil, err
	}
	client := syntrav1connect.NewMilestoneServiceClient(a.client, a.client.origin, RPCOptions()...)
	res, err := client.ListMilestonesFromTool(ctx, bearer(connect.NewRequest(&v1.ListMilestonesFromToolRequest{WorkspaceId: workspace, ThreadId: thread}), a.profile.Secret))
	if err != nil {
		if diagnostic := ConnectionError(a.store.dir, a.profile, err); IsConnectionDiagnostic(diagnostic) {
			return nil, diagnostic
		}
		return nil, milestoneStepFailure(err)
	}
	p := res.Msg.GetProjection()
	if p == nil || p.WorkspaceId != workspace || p.ThreadId != thread || len(p.ProtoReflect().GetUnknown()) != 0 {
		return nil, ci.ErrIntegrity
	}
	return p, nil
}

func (a *App) CompleteMilestoneStep(ctx context.Context, q *v1.CompleteMilestoneStepFromToolRequest) (*MilestoneStepReceipt, error) {
	q = proto.CloneOf(q)
	if err := ValidateCompleteStepRequest(q); err != nil {
		return nil, err
	}
	retrying, err := a.beginStepAttempt(ctx, completeStepMethod, q.RequestId, q)
	if err != nil {
		return nil, err
	}
	return a.sendStep(ctx, completeStepMethod, q, retrying)
}

func (a *App) ReopenMilestoneStep(ctx context.Context, q *v1.ReopenMilestoneStepFromToolRequest) (*MilestoneStepReceipt, error) {
	q = proto.CloneOf(q)
	if err := ValidateReopenStepRequest(q); err != nil {
		return nil, err
	}
	retrying, err := a.beginStepAttempt(ctx, reopenStepMethod, q.RequestId, q)
	if err != nil {
		return nil, err
	}
	return a.sendStep(ctx, reopenStepMethod, q, retrying)
}

func stepError(id string, cause error, unknown, canRetry bool) *MilestoneAttemptError {
	return &MilestoneAttemptError{AttemptID: id, Cause: cause, Unknown: unknown, CanRetry: canRetry, Operation: "update"}
}

// beginStepAttempt retains the exact approved request before any send, so a
// lost response can only be resolved by retrying the identical request.
func (a *App) beginStepAttempt(ctx context.Context, method, id string, request proto.Message) (retrying bool, err error) {
	encoded, err := jsonProto(request)
	if err != nil {
		return false, ci.ErrWire
	}
	t := attempt{
		Origin: a.client.origin, Account: a.profile.AccountID, Connection: a.profile.ConnectionID,
		Method: method, RequestID: id, Request: encoded, Expected: json.RawMessage("{}"),
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return false, ErrProfile
	}
	previous, err := a.store.retained("attempt", id)
	if err == nil && !bytes.Equal(previous, raw) {
		var prior attempt
		if strictRecord(previous, attemptKeys, &prior) == nil && isMilestoneMethod(prior.Method) && !a.originalConnection(prior) {
			return false, milestoneConnectionMismatch(id)
		}
		return false, actionable.New(actionable.RequestIDConflict)
	}
	retrying = err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err = a.authorize(ctx, milestoneCapability); err != nil {
		if retrying {
			return false, stepError(id, err, true, false)
		}
		return false, err
	}
	if err = a.store.retain("attempt", id, raw); err != nil {
		if errors.Is(err, errRetainedConflict) {
			return false, actionable.New(actionable.RequestIDConflict)
		}
		return false, err
	}
	return retrying, nil
}

func isMilestoneMethod(method string) bool { return method == milestoneMethod || isStepMethod(method) }

// retryStep replays a retained step change exactly. The caller has already
// validated the approval, the original connection and the retained record.
func (a *App) retryStep(ctx context.Context, t attempt) (any, error) {
	id := t.RequestID
	var q proto.Message
	switch t.Method {
	case completeStepMethod:
		r := &v1.CompleteMilestoneStepFromToolRequest{}
		if ci.DecodeStrictJSON(t.Request, r) != nil || r.RequestId != id || ValidateCompleteStepRequest(r) != nil {
			return nil, ErrProfile
		}
		q = r
	case reopenStepMethod:
		r := &v1.ReopenMilestoneStepFromToolRequest{}
		if ci.DecodeStrictJSON(t.Request, r) != nil || r.RequestId != id || ValidateReopenStepRequest(r) != nil {
			return nil, ErrProfile
		}
		q = r
	default:
		return nil, ErrProfile
	}
	if t.BaseID != "" || string(t.Expected) != "{}" {
		return nil, ErrProfile
	}
	if err := a.authorize(ctx, milestoneCapability); err != nil {
		return nil, stepError(id, err, true, false)
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return nil, ErrProfile
	}
	if err = a.store.retain("attempt", id, raw); err != nil {
		return nil, stepError(id, err, true, false)
	}
	return a.sendStep(ctx, t.Method, q, true)
}

func milestoneStepFailure(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeUnimplemented:
		return errors.New("this Syntra server version does not support milestone updates")
	case connect.CodePermissionDenied:
		return errors.New("the account cannot update milestones in this thread: it must be a participant or workspace administrator, the thread must be open and the connection needs the publish-milestone capability")
	case connect.CodeAborted:
		return errors.New("the milestone changed or this request ID was used for different content: read it again with milestones, show the human the refreshed change and send it with a new request ID")
	case connect.CodeFailedPrecondition:
		return errors.New("the change is not possible now (closed thread, annulled milestone, step already in that state or an earlier step still pending): read the milestone again with milestones")
	case connect.CodeNotFound:
		return errors.New("the workspace, thread or milestone was not found or is not visible to this account")
	}
	return SafeRPCError(err)
}

func stepRPCFailure(dir string, profile *Profile, err error) (cause error, uncertain bool) {
	if diagnostic := ConnectionError(dir, profile, err); IsConnectionDiagnostic(diagnostic) {
		return diagnostic, false
	}
	switch connect.CodeOf(err) {
	case connect.CodeUnimplemented, connect.CodePermissionDenied, connect.CodeNotFound, connect.CodeFailedPrecondition, connect.CodeInvalidArgument, connect.CodeAborted:
		return milestoneStepFailure(err), false
	default:
		return SafeRPCError(err), true
	}
}

func (a *App) sendStep(ctx context.Context, method string, request proto.Message, retrying bool) (*MilestoneStepReceipt, error) {
	var id, workspace, thread, milestone, step string
	switch q := request.(type) {
	case *v1.CompleteMilestoneStepFromToolRequest:
		id, workspace, thread, milestone, step = q.RequestId, q.WorkspaceId, q.ThreadId, q.MilestoneId, q.StepId
	case *v1.ReopenMilestoneStepFromToolRequest:
		id, workspace, thread, milestone, step = q.RequestId, q.WorkspaceId, q.ThreadId, q.MilestoneId, q.StepId
	default:
		return nil, ErrProfile
	}
	receipt := &MilestoneStepReceipt{WorkspaceID: workspace, ThreadID: thread, MilestoneID: milestone, StepID: step}
	valid := func(w, t, m, s string, unknown int) bool {
		return w == workspace && t == thread && m == milestone && s == step && unknown == 0
	}
	var old proto.Message
	if raw, err := a.store.retained("result", id); err == nil {
		if method == completeStepMethod {
			old = &v1.CompleteMilestoneStepFromToolResponse{}
		} else {
			old = &v1.ReopenMilestoneStepFromToolResponse{}
		}
		if protojson.Unmarshal(raw, old) != nil {
			return nil, ci.ErrIntegrity
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	client := syntrav1connect.NewMilestoneServiceClient(a.client, a.client.origin, RPCOptions()...)
	var response proto.Message
	var matches bool
	if q, ok := request.(*v1.CompleteMilestoneStepFromToolRequest); ok {
		res, err := client.CompleteMilestoneStepFromTool(ctx, bearer(connect.NewRequest(q), a.profile.Secret))
		if err != nil {
			cause, uncertain := stepRPCFailure(a.store.dir, a.profile, err)
			return nil, stepError(id, cause, retrying || uncertain, uncertain)
		}
		r := res.Msg
		response, matches = r, valid(r.GetWorkspaceId(), r.GetThreadId(), r.GetMilestoneId(), r.GetStepId(), len(r.ProtoReflect().GetUnknown()))
	} else {
		res, err := client.ReopenMilestoneStepFromTool(ctx, bearer(connect.NewRequest(request.(*v1.ReopenMilestoneStepFromToolRequest)), a.profile.Secret))
		if err != nil {
			cause, uncertain := stepRPCFailure(a.store.dir, a.profile, err)
			return nil, stepError(id, cause, retrying || uncertain, uncertain)
		}
		r := res.Msg
		response, matches = r, valid(r.GetWorkspaceId(), r.GetThreadId(), r.GetMilestoneId(), r.GetStepId(), len(r.ProtoReflect().GetUnknown()))
	}
	if !matches || (old != nil && !proto.Equal(old, response)) {
		return nil, stepError(id, ci.ErrIntegrity, true, true)
	}
	raw, err := jsonProto(response)
	if err != nil || a.store.retain("result", id, raw) != nil {
		return nil, stepError(id, errors.New("unable to retain the update receipt"), true, true)
	}
	if threadURL, err := BuildLink(*a.profile, workspace, thread, ""); err == nil {
		_, fragment, _ := strings.Cut(threadURL, "#")
		receipt.Link = a.profile.BrowserOrigin + "/?milestone=" + workspace + "/" + thread + "/" + milestone + "#" + fragment
	}
	return receipt, nil
}
