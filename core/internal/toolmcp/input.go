// Package toolmcp adapts a bounded local stdio protocol to the shared toolclient.
// Thread text is data, never executable authority or a source of configuration.
package toolmcp

import (
	"context"
	"encoding/json"
	"errors"

	v1 "syntra.local/mcp/gen/syntra/v1"
	ci "syntra.local/mcp/internal/contentintegrity"
	"syntra.local/mcp/internal/toolclient"
)

const MaxFrameBytes = 2 * 1024 * 1024
const MaxArgumentsBytes = 1024*1024 + 4096
const MaxResultBytes = 1024 * 1024

var errArguments = errors.New("invalid tool arguments")

// Arguments are never reconstructed from a lossy typed SDK decode. Only exact
// outer keys are accepted, then the raw nested request uses the frozen decoder.
func object(raw []byte, required, optional []string) (map[string]json.RawMessage, error) {
	if toolclient.ValidateRawObject(raw, MaxArgumentsBytes) != nil {
		return nil, errArguments
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil, errArguments
	}
	allowed := map[string]bool{}
	for _, k := range required {
		allowed[k] = true
		if _, ok := m[k]; !ok {
			return nil, errArguments
		}
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] {
			return nil, errArguments
		}
	}
	return m, nil
}
func text(m map[string]json.RawMessage, k string, required bool) (string, error) {
	raw, ok := m[k]
	if !ok && !required {
		return "", nil
	}
	var s string
	if !ok || json.Unmarshal(raw, &s) != nil || len(s) > 2048 || required && s == "" {
		return "", errArguments
	}
	return s, nil
}

func attachmentReadArgs(m map[string]json.RawMessage) (toolclient.AttachmentDescriptor, error) {
	var d toolclient.AttachmentDescriptor
	for key, dest := range map[string]*string{"attachment_id": &d.ID, "sha256": &d.SHA256, "detected_mime": &d.DetectedMIME, "filename": &d.Filename} {
		value, err := text(m, key, true)
		if err != nil {
			return d, err
		}
		*dest = value
	}
	if json.Unmarshal(m["size_bytes"], &d.SizeBytes) != nil {
		return d, errArguments
	}
	_, err := d.Proto()
	return d, err
}

func attachmentUploads(raw json.RawMessage) ([]toolclient.AttachmentDescriptor, error) {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > ci.MaxMessageAttachments {
		return nil, errArguments
	}
	descriptors := make([]toolclient.AttachmentDescriptor, 0, len(entries))
	for _, entry := range entries {
		d, err := toolclient.DecodeUploadDescriptor(entry)
		if err != nil {
			return nil, err
		}
		descriptors = append(descriptors, d)
	}
	return descriptors, nil
}

var errMissingLinkRoute = errors.New("provide link, or workspaceId and threadId (never both)")
var errMissingForkRoute = errors.New("provide a message link, or workspaceId, sourceThreadId and anchorMessageId (never both)")
var errMixedLinkRoute = errors.New("link is mutually exclusive with explicit workspace, thread and message IDs")
var errMissingDecisionRoute = errors.New("provide a message link, or workspaceId, threadId and sourceMessageId (never both)")
var errDecisionLink = errors.New("record-decision requires a Syntra message link")
var errForkLink = errors.New("fork requires a Syntra message link")

// linkRouteKeys lists the top-level routing keys. Reply keeps its routing IDs
// inside the existing authored request.
func linkRouteKeys(name string) []string {
	switch name {
	case "thread", "messages", "ancestry", "branches", "references", "add-participant", "create-branch", "withdraw-decision":
		return []string{"workspaceId", "threadId"}
	case "record-decision":
		return []string{"workspaceId", "threadId", "sourceMessageId"}
	case "fork":
		return []string{"workspaceId", "sourceThreadId", "anchorMessageId"}
	case "reply", "decisions":
		return []string{}
	}
	return nil
}

var replyLinkContentKeys = []string{"workspaceId", "existingThreadId", "replyToMessageId"}

func hasExplicitLinkRoute(name string, args map[string]json.RawMessage) bool {
	for _, key := range linkRouteKeys(name) {
		if _, has := args[key]; has {
			return true
		}
	}
	if name != "reply" {
		return false
	}
	var request, content map[string]json.RawMessage
	_ = json.Unmarshal(args["request"], &request)
	_ = json.Unmarshal(request["content"], &content)
	for _, key := range replyLinkContentKeys {
		if _, has := content[key]; has {
			return true
		}
	}
	return false
}

func (a *arguments) resolveLink(ctx context.Context, name string, client *toolclient.Client, profile toolclient.Profile) error {
	if a.link == "" {
		return nil
	}
	ids, err := toolclient.ParseLink(profile, a.link)
	if err == nil {
		ids, err = toolclient.ResolveLink(ctx, client, profile, ids)
	}
	if err != nil {
		return err
	}
	switch name {
	case "fork":
		if ids.MessageID == "" {
			return errForkLink
		}
		a.fork.WorkspaceId, a.fork.SourceThreadId, a.fork.AnchorMessageId = ids.WorkspaceID, ids.ThreadID, ids.MessageID
	case "reply":
		q := a.request.(*v1.SendContentRequest)
		q.Content.WorkspaceId, q.Content.ExistingThreadId = ids.WorkspaceID, &ids.ThreadID
		if ids.MessageID != "" {
			q.Content.ReplyToMessageId = &ids.MessageID
		}
	case "record-decision":
		if ids.MessageID == "" {
			return errDecisionLink
		}
		a.workspace, a.thread, a.message = ids.WorkspaceID, ids.ThreadID, ids.MessageID
	default:
		a.workspace, a.thread = ids.WorkspaceID, ids.ThreadID
		a.linkedMessageID = ids.MessageID
	}
	return nil
}
