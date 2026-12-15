package toolclient

import (
	"context"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

// Branches reads the work tree of a root thread (ADR 0018): its branches with their derived
// states and the synthesis message of each integrated one. Read-only; creating a branch is CreateBranch and
// integrating one stays a human action in the web app.
func (a *App) Branches(ctx context.Context, w, t string) (*v1.ListThreadBranchesResponse, error) {
	if !validUUID(w) || !validUUID(t) {
		return nil, ciInput()
	}
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_READ); e != nil {
		return nil, e
	}
	c := syntrav1connect.NewThreadServiceClient(a.client, a.client.origin, RPCOptions()...)
	r, e := c.ListThreadBranches(ctx, bearer(connect.NewRequest(&v1.ListThreadBranchesRequest{WorkspaceId: w, ThreadId: t}), a.profile.Secret))
	if e != nil {
		return nil, a.authoredRPCError(e)
	}
	for _, entry := range r.Msg.Branches {
		b := entry.GetThread()
		if b == nil || !validUUID(b.Id) || b.WorkspaceId != w || b.GetBranchOf().GetThreadId() != t {
			return nil, ErrProfile
		}
	}
	return r.Msg, nil
}
