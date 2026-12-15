package toolclient

import (
	"context"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
	ci "syntra.local/mcp/internal/contentintegrity"
)

// CreateBranch opens a work branch of a root thread (ADR 0018). It needs the publish capability and acts for the
// connected human, who must be a participant or a workspace administrator. A nil participants selection seeds every
// active participant of the parent; a non-nil one (even empty) seeds only the creator plus those members. The server
// deduplicates an exact retry through requestId. Integrating a branch stays a human action in the web app.
func (a *App) CreateBranch(ctx context.Context, workspace, parent, title, requestID string, participants *v1.ForkParticipantSelection) (*v1.CreateBranchResponse, error) {
	if e := firstError(clientID("workspaceId", workspace), clientID("threadId", parent), clientID("requestId", requestID)); e != nil {
		return nil, e
	}
	if !ci.ValidThreadTitle(title) {
		return nil, clientField("title", "must be one nonblank line of at most 60 characters")
	}
	for _, id := range participants.GetUserIds() {
		if e := clientID("member ID", id); e != nil {
			return nil, e
		}
	}
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_PUBLISH); e != nil {
		return nil, e
	}
	q := &v1.CreateBranchRequest{WorkspaceId: workspace, ParentThreadId: parent, Title: title, RequestId: requestID, Participants: participants}
	c := syntrav1connect.NewThreadServiceClient(a.client, a.client.origin, RPCOptions()...)
	r, e := c.CreateBranch(ctx, bearer(connect.NewRequest(q), a.profile.Secret))
	if e != nil {
		return nil, a.authoredRPCError(e)
	}
	t := r.Msg.GetThread()
	if t.GetId() == "" || t.GetId() == parent || t.GetWorkspaceId() != workspace || t.GetBranchOf().GetThreadId() != parent {
		return nil, ErrProfile
	}
	return r.Msg, nil
}
