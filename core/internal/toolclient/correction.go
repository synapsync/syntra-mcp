package toolclient

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

// EditPublishedMessage binds the reviewed replacement to the exact message revision.
func (a *App) EditPublishedMessage(ctx context.Context, q *v1.EditPublishedMessageRequest) (*v1.EditPublishedMessageResponse, error) {
	if q == nil {
		return nil, clientField("request", "is required")
	}
	if err := firstError(ValidateReplyInput(q.WorkspaceId, q.ThreadId, q.ContextMarkdown), clientID("messageId", q.MessageId),
		clientID("requestId", q.RequestId), clientRevision("expectedRevision", q.ExpectedRevision)); err != nil {
		return nil, err
	}
	if err := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH); err != nil {
		return nil, err
	}
	client := syntrav1connect.NewMessageServiceClient(a.client, a.client.origin, RPCOptions()...)
	res, err := client.EditPublishedMessage(ctx, bearer(connect.NewRequest(q), a.profile.Secret))
	if err != nil {
		switch connect.CodeOf(err) {
		case connect.CodeAborted:
			return nil, errors.New("edit conflict: read the current message revision and review the replacement before trying again")
		case connect.CodeFailedPrecondition:
			var rpcErr *connect.Error
			if errors.As(err, &rpcErr) && rpcErr.Message() == "A recipient has already read this message." {
				return nil, errors.New("edit unavailable: a recipient has already read this message")
			}
			return nil, errors.New("edit unavailable: check that the thread is open, the message still exists and the request ID was not used for a different edit")
		default:
			return nil, a.authoredRPCError(err)
		}
	}
	m := res.Msg.GetMessage()
	if m.GetId() != q.MessageId || m.GetWorkspaceId() != q.WorkspaceId || m.GetThreadId() != q.ThreadId || m.GetAuthorUserId() != a.profile.AccountID {
		return nil, ErrProfile
	}
	return res.Msg, nil
}
