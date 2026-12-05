package toolclient

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	rpc "syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

const QueueApprovalInstructions = "Use reviewed only after the owner approves the exact outcome in this session. Use skip-review only when the owner asks to submit it without confirming it; the proposal stays pending for web confirmation."

func IsQueueCommand(name string) bool {
	switch name {
	case "queue-list", "queue-take", "queue-heartbeat", "queue-release", "queue-complete":
		return true
	}
	return false
}

// QueueInput is shared by CLI and MCP. Revisions are passed as decimal strings
// so tools can copy any int64 revision without losing precision in JSON.
type QueueInput struct {
	WorkspaceID, ItemID, ExpectedNextItemID, RequestID, Revision string
	State, PageToken, Outcome, Approval                          string
	PageSize                                                     int32
}

func (in QueueInput) Request(command string) (proto.Message, error) {
	if err := clientID("workspaceId", in.WorkspaceID); err != nil {
		return nil, err
	}
	ws := in.WorkspaceID
	if command == "queue-list" {
		var state v1.WorkQueueState
		switch in.State {
		case "", "queued":
			state = v1.WorkQueueState_WORK_QUEUE_STATE_QUEUED
		case "in_progress":
			state = v1.WorkQueueState_WORK_QUEUE_STATE_IN_PROGRESS
		case "done":
			state = v1.WorkQueueState_WORK_QUEUE_STATE_DONE
		case "dismissed":
			state = v1.WorkQueueState_WORK_QUEUE_STATE_DISMISSED
		default:
			return nil, clientField("state", "must be queued, in_progress, done or dismissed")
		}
		if in.PageSize < 0 || in.PageSize > 100 {
			return nil, clientField("pageSize", "must be between 0 and 100")
		}
		return &v1.ListWorkQueueItemsRequest{WorkspaceId: ws, State: state, PageSize: in.PageSize, PageToken: in.PageToken}, nil
	}

	rid, item := in.RequestID, in.ItemID
	if err := clientID("requestId", rid); err != nil {
		return nil, err
	}
	rev, err := strconv.ParseInt(in.Revision, 10, 64)
	if err != nil || rev <= 0 || strconv.FormatInt(rev, 10) != in.Revision {
		return nil, clientField("revision", "must be the exact positive decimal revision from the queue")
	}
	if command == "queue-take" && item == "" {
		if err := clientID("expectedNextItemId", in.ExpectedNextItemID); err != nil {
			return nil, err
		}
		return &v1.TakeWorkQueueItemRequest{WorkspaceId: ws, ExpectedNextItemId: in.ExpectedNextItemID, RequestId: rid, Revision: rev}, nil
	}
	if in.ExpectedNextItemID != "" {
		return nil, clientField("expectedNextItemId", "requires taking the next item by its observed queue head")
	}
	if err := clientID("itemId", item); err != nil {
		return nil, err
	}
	switch command {
	case "queue-take":
		return &v1.TakeWorkQueueItemRequest{WorkspaceId: ws, ItemId: item, RequestId: rid, Revision: rev}, nil
	case "queue-heartbeat":
		return &v1.HeartbeatWorkQueueClaimRequest{WorkspaceId: ws, ItemId: item, RequestId: rid, Revision: rev}, nil
	case "queue-release":
		return &v1.ReleaseWorkQueueClaimRequest{WorkspaceId: ws, ItemId: item, RequestId: rid, Revision: rev}, nil
	case "queue-complete":
		var outcome v1.WorkQueueOutcome
		switch in.Outcome {
		case "resolved":
			outcome = v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_RESOLVED
		case "consulted":
			outcome = v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_CONSULTED
		case "no_action":
			outcome = v1.WorkQueueOutcome_WORK_QUEUE_OUTCOME_NO_ACTION
		default:
			return nil, clientField("outcome", "must be resolved, consulted or no_action")
		}
		if in.Approval != "reviewed" && in.Approval != "skip-review" {
			return nil, clientField("approval", "must be reviewed or skip-review. "+QueueApprovalInstructions)
		}
		return &v1.ProposeWorkQueueOutcomeRequest{
			WorkspaceId: ws, ItemId: item, RequestId: rid, Revision: rev,
			Outcome: outcome, OwnerApproved: in.Approval == "reviewed",
		}, nil
	default:
		return nil, errors.New("unsupported work queue operation")
	}
}

type queueMutationReply interface {
	GetItem() *v1.WorkQueueItem
	GetReplayed() bool
}

func (a *App) WorkQueue(ctx context.Context, request proto.Message) (json.RawMessage, error) {
	if err := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_WORK_QUEUE); err != nil {
		return nil, err
	}
	client := rpc.NewWorkQueueServiceClient(a.client, a.client.origin, RPCOptions()...)
	secret := a.profile.Secret
	switch q := request.(type) {
	case *v1.ListWorkQueueItemsRequest:
		resp, err := client.ListWorkQueueItems(ctx, bearer(connect.NewRequest(q), secret))
		if err != nil {
			return nil, a.queueError(err)
		}
		items := make([]json.RawMessage, 0, len(resp.Msg.Items))
		for _, item := range resp.Msg.Items {
			raw, err := a.queueItem(item, q.WorkspaceId)
			if err != nil {
				return nil, err
			}
			items = append(items, raw)
		}
		return json.Marshal(struct {
			Items         []json.RawMessage `json:"items"`
			NextPageToken string            `json:"nextPageToken,omitempty"`
		}{items, resp.Msg.NextPageToken})
	case *v1.TakeWorkQueueItemRequest:
		resp, err := client.TakeWorkQueueItem(ctx, bearer(connect.NewRequest(q), secret))
		id := q.ItemId
		if id == "" {
			id = q.ExpectedNextItemId
		}
		return queueMutationResult(a, resp, err, q.WorkspaceId, id)
	case *v1.HeartbeatWorkQueueClaimRequest:
		resp, err := client.HeartbeatWorkQueueClaim(ctx, bearer(connect.NewRequest(q), secret))
		return queueMutationResult(a, resp, err, q.WorkspaceId, q.ItemId)
	case *v1.ReleaseWorkQueueClaimRequest:
		resp, err := client.ReleaseWorkQueueClaim(ctx, bearer(connect.NewRequest(q), secret))
		return queueMutationResult(a, resp, err, q.WorkspaceId, q.ItemId)
	case *v1.ProposeWorkQueueOutcomeRequest:
		resp, err := client.ProposeWorkQueueOutcome(ctx, bearer(connect.NewRequest(q), secret))
		return queueMutationResult(a, resp, err, q.WorkspaceId, q.ItemId)
	default:
		return nil, errors.New("unsupported work queue operation")
	}
}

func queueMutationResult[T any, P interface {
	*T
	queueMutationReply
}](a *App, res *connect.Response[T], err error, workspaceID, itemID string) (json.RawMessage, error) {
	if err != nil {
		return nil, a.queueError(err)
	}
	reply := P(res.Msg)
	item := reply.GetItem()
	if item.GetId() != itemID {
		return nil, ErrProfile
	}
	raw, err := a.queueItem(item, workspaceID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Item     json.RawMessage `json:"item"`
		Replayed bool            `json:"replayed"`
	}{raw, reply.GetReplayed()})
}

func (a *App) queueItem(item *v1.WorkQueueItem, workspaceID string) (json.RawMessage, error) {
	if !validUUID(item.GetId()) || item.GetWorkspaceId() != workspaceID {
		return nil, ErrProfile
	}
	raw, err := jsonProto(item)
	if err != nil || item.SourceUnavailable || ValidateLinkOrigin(*a.profile) != nil {
		return raw, err
	}
	if item.SourceMessageId == "" {
		return nil, ErrProfile
	}
	link, err := BuildLink(*a.profile, item.WorkspaceId, item.SourceThreadId, item.SourceMessageId)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	fields["link"], _ = json.Marshal(link)
	return json.Marshal(fields)
}

func (a *App) queueError(err error) error {
	mapped := ConnectionError(a.store.dir, a.profile, err)
	if IsConnectionDiagnostic(mapped) {
		return mapped
	}
	switch connect.CodeOf(err) {
	case connect.CodeAborted:
		return errors.New("work queue revision or head changed; list the queue again")
	case connect.CodeFailedPrecondition:
		return errors.New("work queue operation unavailable in this state or request ID cannot be replayed; list the queue again")
	case connect.CodeNotFound:
		return errors.New("work queue item or workspace unavailable; list the queue again")
	case connect.CodePermissionDenied:
		return errors.New("work queue operation denied; check access and the current claim holder")
	default:
		return SafeRPCError(err)
	}
}
