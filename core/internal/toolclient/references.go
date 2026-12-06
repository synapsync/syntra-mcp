package toolclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/gen/syntra/v1/syntrav1connect"
)

var (
	// ErrReferenceTargetUnavailable is returned neutrally for both missing and
	// inaccessible queried threads so CLI and MCP never disclose existence.
	ErrReferenceTargetUnavailable = errors.New("thread or workspace is missing or inaccessible; nothing was changed")
	// ErrReferencesUnsupported identifies servers that do not implement ListThreadReferences.
	ErrReferencesUnsupported = errors.New("server does not support thread references discovery (unimplemented); nothing was changed")
	// ErrReferencesInvalidRequest reports invalid parameters or expired cursors.
	ErrReferencesInvalidRequest = errors.New("invalid references query or expired cursor; retry without --cursor")
	// ErrReferencesTransient reports temporary RPC or transport failures during read.
	ErrReferencesTransient = errors.New("thread references read temporarily failed; nothing was changed")
)

// IsReferencesDiagnostic reports whether err is a safe, categorized references
// read failure suitable for direct CLI and MCP reporting.
func IsReferencesDiagnostic(err error) bool {
	return errors.Is(err, ErrReferenceTargetUnavailable) ||
		errors.Is(err, ErrReferencesUnsupported) ||
		errors.Is(err, ErrReferencesInvalidRequest) ||
		errors.Is(err, ErrReferencesTransient)
}

// ReferencesOptions configures one paginated read-only reference query.
type ReferencesOptions struct {
	Direction string
	Limit     int32
	Cursor    string
}

// ThreadReferenceEntry represents one authorized published reference row.
type ThreadReferenceEntry struct {
	WorkspaceID        string  `json:"workspaceId"`
	SourceThreadID     string  `json:"sourceThreadId"`
	SourceThreadTitle  string  `json:"sourceThreadTitle"`
	SourceMessageID    string  `json:"sourceMessageId"`
	SourceAuthorUserID string  `json:"sourceAuthorUserId"`
	SourcePublishedAt  string  `json:"sourcePublishedAt,omitempty"`
	SourceBodyExcerpt  string  `json:"sourceBodyExcerpt"`
	TargetThreadID     string  `json:"targetThreadId"`
	TargetThreadTitle  string  `json:"targetThreadTitle"`
	TargetMessageID    *string `json:"targetMessageId,omitempty"`
	URL                string  `json:"url"`
	SourceURL          string  `json:"sourceUrl"`
}

// ThreadReferencesPage holds one authorized page of incoming or outgoing references.
type ThreadReferencesPage struct {
	WorkspaceID   string                 `json:"workspaceId"`
	ThreadID      string                 `json:"threadId"`
	Direction     string                 `json:"direction"`
	References    []ThreadReferenceEntry `json:"references"`
	NextPageToken string                 `json:"nextPageToken,omitempty"`
}

// ValidateReferencesOptions checks direction, limit, and cursor bounds locally
// before acquiring a profile or issuing any network call.
func ValidateReferencesOptions(opts ReferencesOptions) (string, v1.ThreadReferenceDirection, error) {
	dir := opts.Direction
	if dir == "" {
		dir = "incoming"
	}
	var wireDir v1.ThreadReferenceDirection
	switch dir {
	case "incoming":
		wireDir = v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_INCOMING
	case "outgoing":
		wireDir = v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_OUTGOING
	default:
		return "", v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_UNSPECIFIED, errors.New("direction must be incoming or outgoing")
	}
	if opts.Limit < 0 || opts.Limit > 100 {
		return "", v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_UNSPECIFIED, errors.New("limit must be between 1 and 100")
	}
	if len(opts.Cursor) > 2048 {
		return "", v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_UNSPECIFIED, errors.New("cursor exceeds 2048 bytes")
	}
	for i := 0; i < len(opts.Cursor); i++ {
		if opts.Cursor[i] < 0x21 || opts.Cursor[i] > 0x7e {
			return "", v1.ThreadReferenceDirection_THREAD_REFERENCE_DIRECTION_UNSPECIFIED, errors.New("cursor must be printable ASCII")
		}
	}
	return dir, wireDir, nil
}

// References queries ThreadService.ListThreadReferences under READ capability
// without modifying read/review state or emitting notifications.
func (a *App) References(ctx context.Context, w, t string, opts ReferencesOptions) (*ThreadReferencesPage, error) {
	if !validUUID(w) || !validUUID(t) {
		return nil, ciInput()
	}
	dir, wireDir, err := ValidateReferencesOptions(opts)
	if err != nil {
		return nil, err
	}
	if e := a.authorize(ctx, v1.ToolCapability_TOOL_CAPABILITY_READ); e != nil {
		return nil, e
	}
	client := syntrav1connect.NewThreadServiceClient(a.client, a.client.origin, RPCOptions()...)
	res, e := client.ListThreadReferences(ctx, bearer(connect.NewRequest(&v1.ListThreadReferencesRequest{
		WorkspaceId: w,
		ThreadId:    t,
		Direction:   wireDir,
		PageSize:    opts.Limit,
		PageToken:   opts.Cursor,
	}), a.profile.Secret))
	if e != nil {
		return nil, a.referencesRPCError(e)
	}
	if res == nil || res.Msg == nil {
		return nil, ErrProfile
	}
	next := res.Msg.NextPageToken
	if len(next) > 2048 || (next != "" && next == opts.Cursor) {
		return nil, ErrProfile
	}
	hasBrowserOrigin := ValidateLinkOrigin(*a.profile) == nil
	entries := make([]ThreadReferenceEntry, 0, len(res.Msg.References))
	seen := make(map[string]bool, len(res.Msg.References))
	for _, ref := range res.Msg.References {
		if ref == nil || ref.WorkspaceId != w ||
			!validUUID(ref.SourceThreadId) || !validUUID(ref.SourceMessageId) ||
			!validUUID(ref.SourceAuthorUserId) || !validUUID(ref.TargetThreadId) {
			return nil, ErrProfile
		}
		if dir == "incoming" && ref.TargetThreadId != t {
			return nil, ErrProfile
		}
		if dir == "outgoing" && ref.SourceThreadId != t {
			return nil, ErrProfile
		}
		var targetMsgID string
		var targetMsgPtr *string
		if ref.TargetMessageId != nil {
			if !validUUID(*ref.TargetMessageId) {
				return nil, ErrProfile
			}
			targetMsgID = *ref.TargetMessageId
			copyID := targetMsgID
			targetMsgPtr = &copyID
		}
		dedupeKey := ref.SourceMessageId + ":" + ref.TargetThreadId + ":" + targetMsgID
		if seen[dedupeKey] {
			return nil, ErrProfile
		}
		seen[dedupeKey] = true

		publishedAt := ""
		if ref.SourcePublishedAt != nil {
			if ref.SourcePublishedAt.CheckValid() != nil {
				return nil, ErrProfile
			}
			publishedAt = ref.SourcePublishedAt.AsTime().UTC().Format(time.RFC3339Nano)
		}

		targetURL := ref.Url
		sourceURL := ref.SourceUrl
		if hasBrowserOrigin {
			if built, err := BuildLink(*a.profile, w, ref.TargetThreadId, targetMsgID); err == nil {
				targetURL = built
			}
			if built, err := BuildLink(*a.profile, w, ref.SourceThreadId, ref.SourceMessageId); err == nil {
				sourceURL = built
			}
		} else {
			if targetURL == "" {
				targetURL = threadLinkPrefix + w + "/" + ref.TargetThreadId
				if targetMsgID != "" {
					targetURL += "/m/" + targetMsgID
				}
			}
			if sourceURL == "" {
				sourceURL = threadLinkPrefix + w + "/" + ref.SourceThreadId + "/m/" + ref.SourceMessageId
			}
		}

		entries = append(entries, ThreadReferenceEntry{
			WorkspaceID:        w,
			SourceThreadID:     ref.SourceThreadId,
			SourceThreadTitle:  ref.SourceThreadTitle,
			SourceMessageID:    ref.SourceMessageId,
			SourceAuthorUserID: ref.SourceAuthorUserId,
			SourcePublishedAt:  publishedAt,
			SourceBodyExcerpt:  ref.SourceBodyExcerpt,
			TargetThreadID:     ref.TargetThreadId,
			TargetThreadTitle:  ref.TargetThreadTitle,
			TargetMessageID:    targetMsgPtr,
			URL:                targetURL,
			SourceURL:          sourceURL,
		})
	}
	return &ThreadReferencesPage{
		WorkspaceID:   w,
		ThreadID:      t,
		Direction:     dir,
		References:    entries,
		NextPageToken: next,
	}, nil
}

// MarshalReferencesJSON encodes a references page without HTML escaping so
// titles and canonical URLs stay clean for CLI and MCP consumers.
func MarshalReferencesJSON(page *ThreadReferencesPage) ([]byte, error) {
	if page == nil {
		return nil, ErrProfile
	}
	return marshalLinkOutput(page)
}

func (a *App) referencesRPCError(err error) error {
	mapped := ConnectionError(a.store.dir, a.profile, err)
	if IsConnectionDiagnostic(mapped) {
		return mapped
	}
	switch connect.CodeOf(err) {
	case connect.CodeNotFound, connect.CodePermissionDenied:
		return ErrReferenceTargetUnavailable
	case connect.CodeUnimplemented:
		return ErrReferencesUnsupported
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition:
		return ErrReferencesInvalidRequest
	default:
		return fmt.Errorf("%w (%s)", ErrReferencesTransient, connect.CodeOf(err))
	}
}
