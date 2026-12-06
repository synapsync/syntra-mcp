package toolclient

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

func TestReferencesIncomingOutgoingPaginationAndLinks(t *testing.T) {
	app, f, _, _ := setupContent(t)
	app.profile.Version = 2
	app.profile.Method = browserLoginMethod
	app.profile.BrowserOrigin = "https://syntra.example"
	app.profile.Config.ProviderOrigin = ""
	app.profile.Config.PublishableKey = ""
	f.mu.Lock()
	f.p.Version = 2
	f.p.Method = browserLoginMethod
	f.p.BrowserOrigin = "https://syntra.example"
	f.p.Config.ProviderOrigin = ""
	f.p.Config.PublishableKey = ""
	f.mu.Unlock()

	targetThread := uid(20)
	targetMsg := uid(21)
	sourceThread := uid(30)
	sourceMsg1 := uid(31)
	sourceMsg2 := uid(32)
	ts1 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	ts2 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)

	var seen []*v1.ListThreadReferencesRequest
	f.listThreadRefs = func(req *v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		seen = append(seen, req)
		if req.Direction == v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_INCOMING {
			if req.PageToken == "" {
				return connect.NewResponse(&v1.ListThreadReferencesResponse{
					References: []*v1.ThreadReference{{
						WorkspaceId:        workspaceID,
						SourceThreadId:     sourceThread,
						SourceThreadTitle:  "Source <A>",
						SourceMessageId:    sourceMsg1,
						SourceAuthorUserId: accountA,
						SourcePublishedAt:  timestamppb.New(ts1),
						SourceBodyExcerpt:  "See target message",
						TargetThreadId:     targetThread,
						TargetThreadTitle:  "Target <B>",
						TargetMessageId:    &targetMsg,
						Url:                "/#thread/" + workspaceID + "/" + targetThread + "/m/" + targetMsg,
						SourceUrl:          "/#thread/" + workspaceID + "/" + sourceThread + "/m/" + sourceMsg1,
					}},
					NextPageToken: "cursor-page-2",
				}), nil
			}
			return connect.NewResponse(&v1.ListThreadReferencesResponse{
				References: []*v1.ThreadReference{{
					WorkspaceId:        workspaceID,
					SourceThreadId:     sourceThread,
					SourceThreadTitle:  "Source <A>",
					SourceMessageId:    sourceMsg2,
					SourceAuthorUserId: accountB,
					SourcePublishedAt:  timestamppb.New(ts2),
					SourceBodyExcerpt:  "Thread-level mention",
					TargetThreadId:     targetThread,
					TargetThreadTitle:  "Target <B>",
					Url:                "/#thread/" + workspaceID + "/" + targetThread,
					SourceUrl:          "/#thread/" + workspaceID + "/" + sourceThread + "/m/" + sourceMsg2,
				}},
			}), nil
		}
		return connect.NewResponse(&v1.ListThreadReferencesResponse{
			References: []*v1.ThreadReference{{
				WorkspaceId:        workspaceID,
				SourceThreadId:     sourceThread,
				SourceThreadTitle:  "Source <A>",
				SourceMessageId:    sourceMsg1,
				SourceAuthorUserId: accountA,
				SourcePublishedAt:  timestamppb.New(ts1),
				SourceBodyExcerpt:  "Outgoing ref",
				TargetThreadId:     targetThread,
				TargetThreadTitle:  "Target <B>",
				TargetMessageId:    &targetMsg,
			}},
		}), nil
	}

	ctx := context.Background()
	page1, err := app.References(ctx, workspaceID, targetThread, ReferencesOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page1.Direction != "incoming" || page1.NextPageToken != "cursor-page-2" || len(page1.References) != 1 {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	ref1 := page1.References[0]
	if ref1.TargetMessageID == nil || *ref1.TargetMessageID != targetMsg {
		t.Fatalf("missing target message id: %+v", ref1)
	}
	wantURL := "https://syntra.example/#thread/" + workspaceID + "/" + targetThread + "/m/" + targetMsg
	wantSourceURL := "https://syntra.example/#thread/" + workspaceID + "/" + sourceThread + "/m/" + sourceMsg1
	if ref1.URL != wantURL || ref1.SourceURL != wantSourceURL {
		t.Fatalf("unexpected canonical links: url=%q sourceUrl=%q", ref1.URL, ref1.SourceURL)
	}
	raw, err := MarshalReferencesJSON(page1)
	if err != nil || strings.Contains(string(raw), `\u003c`) {
		t.Fatalf("MarshalReferencesJSON escaped HTML or failed: %v %s", err, raw)
	}

	page2, err := app.References(ctx, workspaceID, targetThread, ReferencesOptions{Direction: "incoming", Limit: 1, Cursor: page1.NextPageToken})
	if err != nil {
		t.Fatal(err)
	}
	if page2.NextPageToken != "" || len(page2.References) != 1 || page2.References[0].TargetMessageID != nil {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	outPage, err := app.References(ctx, workspaceID, sourceThread, ReferencesOptions{Direction: "outgoing"})
	if err != nil {
		t.Fatal(err)
	}
	if outPage.Direction != "outgoing" || len(outPage.References) != 1 || outPage.References[0].SourceThreadID != sourceThread {
		t.Fatalf("unexpected outgoing page: %+v", outPage)
	}
	if len(seen) != 3 || seen[0].Direction != v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_INCOMING ||
		seen[1].PageToken != "cursor-page-2" || seen[2].Direction != v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_OUTGOING {
		t.Fatalf("unexpected RPC sequence: %+v", seen)
	}
}

func TestReferencesEmptyAndErrorDifferentiation(t *testing.T) {
	app, f, _, _ := setupContent(t)
	ctx := context.Background()
	targetThread := uid(40)

	// Empty list succeeds with [] (never null) and no error.
	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return connect.NewResponse(&v1.ListThreadReferencesResponse{}), nil
	}
	empty, err := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalReferencesJSON(empty)
	if err != nil || !strings.Contains(string(raw), `"references":[]`) {
		t.Fatalf("empty references JSON = %s (%v)", raw, err)
	}

	// Missing and inaccessible queried threads produce the exact same neutral response.
	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("secret-missing-detail"))
	}
	_, notFoundErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("secret-denied-detail"))
	}
	_, deniedErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	if !errors.Is(notFoundErr, ErrReferenceTargetUnavailable) || !errors.Is(deniedErr, ErrReferenceTargetUnavailable) || notFoundErr.Error() != deniedErr.Error() {
		t.Fatalf("missing=%v denied=%v; want identical neutral error", notFoundErr, deniedErr)
	}
	if strings.Contains(notFoundErr.Error(), "secret-") || strings.Contains(deniedErr.Error(), "secret-") {
		t.Fatalf("error leaked remote message: %v / %v", notFoundErr, deniedErr)
	}

	// Unsupported server (unimplemented) is distinct from empty, unavailable, and transient.
	f.listThreadRefs = nil
	_, unimplErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	if !errors.Is(unimplErr, ErrReferencesUnsupported) {
		t.Fatalf("unimplemented got %v, want ErrReferencesUnsupported", unimplErr)
	}

	// Transient read failure is distinct.
	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("db-restarting"))
	}
	_, transientErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	if !errors.Is(transientErr, ErrReferencesTransient) || strings.Contains(transientErr.Error(), "db-restarting") {
		t.Fatalf("transient got %v", transientErr)
	}

	// Invalid cursor / argument from server.
	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("expired"))
	}
	_, invalidErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{Cursor: "old"})
	if !errors.Is(invalidErr, ErrReferencesInvalidRequest) {
		t.Fatalf("invalid cursor got %v", invalidErr)
	}

	// READ-only profile succeeds, while server READ denial and Unauthenticated map to connection diagnostics.
	readOnly := []v1.ToolCapability{v1.ToolCapability_TOOL_CAPABILITY_READ}
	app.profile.Config.Capabilities = readOnly
	f.mu.Lock()
	f.p.Config.Capabilities = readOnly
	f.mu.Unlock()
	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return connect.NewResponse(&v1.ListThreadReferencesResponse{}), nil
	}
	if _, err := app.References(ctx, workspaceID, targetThread, ReferencesOptions{}); err != nil {
		t.Fatalf("READ-only profile failed: %v", err)
	}

	f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
		return nil, actionable.DeniedCapability(v1.ToolCapability_TOOL_CAPABILITY_READ)
	}
	_, capErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	var missing *MissingCapability
	if !errors.As(capErr, &missing) || missing.Required != v1.ToolCapability_TOOL_CAPABILITY_READ {
		t.Fatalf("capability got %v", capErr)
	}

	f.mu.Lock()
	f.deny = true
	f.mu.Unlock()
	_, unauthErr := app.References(ctx, workspaceID, targetThread, ReferencesOptions{})
	var unavail *ConnectionUnavailable
	if !errors.As(unauthErr, &unavail) || !unavail.renew {
		t.Fatalf("unauthenticated got %v", unauthErr)
	}
}

func TestReferencesRejectsTamperedResponsesAndBadInputs(t *testing.T) {
	app, f, _, _ := setupContent(t)
	ctx := context.Background()
	targetThread := uid(50)
	sourceThread := uid(51)
	sourceMsg := uid(52)

	for name, opts := range map[string]ReferencesOptions{
		"bad direction":  {Direction: "both"},
		"negative limit": {Limit: -1},
		"oversize limit": {Limit: 101},
		"space cursor":   {Cursor: "bad cursor"},
		"long cursor":    {Cursor: strings.Repeat("a", 2049)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := app.References(ctx, workspaceID, targetThread, opts); err == nil {
				t.Fatal("accepted invalid options")
			}
		})
	}

	cases := map[string]func() *v1.ListThreadReferencesResponse{
		"wrong workspace": func() *v1.ListThreadReferencesResponse {
			return &v1.ListThreadReferencesResponse{References: []*v1.ThreadReference{{
				WorkspaceId: uid(99), SourceThreadId: sourceThread, SourceMessageId: sourceMsg, SourceAuthorUserId: accountA, TargetThreadId: targetThread,
			}}}
		},
		"wrong target thread for incoming": func() *v1.ListThreadReferencesResponse {
			return &v1.ListThreadReferencesResponse{References: []*v1.ThreadReference{{
				WorkspaceId: workspaceID, SourceThreadId: sourceThread, SourceMessageId: sourceMsg, SourceAuthorUserId: accountA, TargetThreadId: uid(99),
			}}}
		},
		"repeated cursor": func() *v1.ListThreadReferencesResponse {
			return &v1.ListThreadReferencesResponse{NextPageToken: "same-cursor"}
		},
		"duplicate entry": func() *v1.ListThreadReferencesResponse {
			row := &v1.ThreadReference{WorkspaceId: workspaceID, SourceThreadId: sourceThread, SourceMessageId: sourceMsg, SourceAuthorUserId: accountA, TargetThreadId: targetThread}
			return &v1.ListThreadReferencesResponse{References: []*v1.ThreadReference{row, row}}
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			f.listThreadRefs = func(*v1.ListThreadReferencesRequest) (*connect.Response[v1.ListThreadReferencesResponse], error) {
				return connect.NewResponse(build()), nil
			}
			opts := ReferencesOptions{}
			if name == "repeated cursor" {
				opts.Cursor = "same-cursor"
			}
			_, err := app.References(ctx, workspaceID, targetThread, opts)
			if !errors.Is(err, ErrProfile) {
				t.Fatalf("got %v, want ErrProfile", err)
			}
		})
	}
	_ = json.Valid
}
