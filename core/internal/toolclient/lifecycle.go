package toolclient

import (
	"context"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

// CloseThread sends the exact revision and request ID reviewed by the caller.
// The server checks the connected account's current workspace role.
func (a *App) CloseThread(ctx context.Context, q *v1.CloseThreadRequest) (*v1.CloseThreadResponse, error) {
	if err := firstError(clientID("workspaceId", q.WorkspaceId), clientID("threadId", q.ThreadId),
		clientID("requestId", q.RequestId), clientRevision("expectedRevision", q.ExpectedRevision)); err != nil {
		return nil, err
	}
	if err := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH); err != nil {
		return nil, err
	}
	client := syntrav1connect.NewThreadServiceClient(a.client, a.client.origin, RPCOptions()...)
	response, err := client.CloseThread(ctx, bearer(connect.NewRequest(q), a.profile.Secret))
	if err != nil {
		return nil, a.authoredRPCError(err)
	}
	thread := response.Msg.GetThread()
	if thread.GetId() != q.ThreadId || thread.GetWorkspaceId() != q.WorkspaceId {
		return nil, ErrProfile
	}
	return response.Msg, nil
}
