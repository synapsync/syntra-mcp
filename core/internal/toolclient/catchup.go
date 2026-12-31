package toolclient

import (
	"context"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

func ValidateCatchUpRequest(q *v1.GetThreadCatchUpRequest) error {
	if err := firstError(clientID("workspace_id", q.GetWorkspaceId()), clientID("thread_id", q.GetThreadId())); err != nil {
		return err
	}
	if q.SinceMessageId != nil {
		return clientID("since_message_id", *q.SinceMessageId)
	}
	return nil
}

// GetThreadCatchUp reads a private briefing with no changes to receipts or thread state.
func (a *App) GetThreadCatchUp(ctx context.Context, q *v1.GetThreadCatchUpRequest) (*v1.GetThreadCatchUpResponse, error) {
	if err := ValidateCatchUpRequest(q); err != nil {
		return nil, err
	}
	if err := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_READ); err != nil {
		return nil, err
	}
	res, err := a.client.CatchUp().GetThreadCatchUp(ctx, bearer(connect.NewRequest(q), a.profile.Secret))
	if err != nil {
		return nil, a.authoredRPCError(err)
	}
	if res.Msg.GetThreadId() != q.ThreadId {
		return nil, ErrProfile
	}
	return res.Msg, nil
}
