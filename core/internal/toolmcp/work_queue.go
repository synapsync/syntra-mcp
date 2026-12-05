package toolmcp

import (
	"encoding/json"

	"google.golang.org/protobuf/proto"
	"syntra.local/mcp/internal/toolclient"
)

func queueFields(name string) (required, optional []string) {
	required = []string{"workspaceId"}
	if name == "queue-list" {
		return required, []string{"state", "pageSize", "pageToken"}
	}
	required = append(required, "revision", "requestId")
	if name == "queue-take" {
		return required, []string{"itemId", "expectedNextItemId"}
	}
	required = append(required, "itemId")
	if name == "queue-complete" {
		required = append(required, "outcome", "approval")
	}
	return required, nil
}

func queueRequest(name string, raw json.RawMessage) (proto.Message, error) {
	required, optional := queueFields(name)
	fields, err := object(raw, required, optional)
	if err != nil {
		return nil, err
	}
	if name == "queue-take" {
		_, byID := fields["itemId"]
		_, byHead := fields["expectedNextItemId"]
		if byID == byHead {
			return nil, errArguments
		}
	}
	var in toolclient.QueueInput
	for key, dest := range map[string]*string{
		"workspaceId": &in.WorkspaceID, "itemId": &in.ItemID,
		"expectedNextItemId": &in.ExpectedNextItemID, "requestId": &in.RequestID,
		"revision": &in.Revision, "state": &in.State, "pageToken": &in.PageToken,
		"outcome": &in.Outcome, "approval": &in.Approval,
	} {
		if _, present := fields[key]; present {
			*dest, err = text(fields, key, true)
			if err != nil {
				return nil, err
			}
		}
	}
	if size, present := fields["pageSize"]; present {
		var value *int32
		if json.Unmarshal(size, &value) != nil || value == nil {
			return nil, errArguments
		}
		in.PageSize = *value
	}
	return in.Request(name)
}

func queueSchema(name string) (map[string]any, string) {
	const readSource = " Returns queue metadata and the owner's instruction. Use thread or messages to read the source. The item link is included with an HTTPS browser-login profile when the source is available."
	const retry = " Resend the same arguments and requestId after an uncertain result. If replayed is true, list the current queue before acting on the historical result."
	required, optional := queueFields(name)
	properties := make(map[string]any, len(required)+len(optional))
	for _, key := range append(append([]string{}, required...), optional...) {
		properties[key] = map[string]any{"type": "string", "minLength": 1, "maxLength": 36}
	}
	properties["workspaceId"] = map[string]any{"type": "string", "description": "Explicit authorized workspace UUID.", "minLength": 36, "maxLength": 36}
	schema := map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	if name == "queue-list" {
		properties["state"] = map[string]any{"type": "string", "enum": []string{"queued", "in_progress", "done", "dismissed"}, "default": "queued"}
		properties["pageToken"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 2048, "description": "Use nextPageToken from the last page with the same state and page size."}
		properties["pageSize"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 100, "default": 25}
		return schema, "List your own work queue in one workspace, oldest first. Listing also expires stale claims and retires old completed entries, so it is not a pure read. Requires WORK_QUEUE." + readSource
	}
	properties["revision"] = map[string]any{"type": "string", "pattern": "^[1-9][0-9]{0,18}$", "description": "Exact decimal revision string from the current queue item."}
	properties["requestId"] = map[string]any{"type": "string", "minLength": 36, "maxLength": 36, "description": "Fresh UUID. Keep the same ID for an exact retry."}
	description := ""
	switch name {
	case "queue-take":
		properties["itemId"] = map[string]any{"type": "string", "minLength": 36, "maxLength": 36, "description": "ID of a specific queued item. Send exactly one of itemId and expectedNextItemId; sending both or neither is rejected."}
		properties["expectedNextItemId"] = map[string]any{"type": "string", "minLength": 36, "maxLength": 36, "description": "ID of the first result from queue-list with state queued. Send exactly one of itemId and expectedNextItemId; sending both or neither is rejected. Copy that same item's revision."}
		description = "Take a queued item when the owner asks. Pass itemId to take a specific item, or expectedNextItemId to bind a take-next request to the observed head."
	case "queue-heartbeat":
		description = "Renew your current claim for 30 minutes. Copy the new revision from the result."
	case "queue-release":
		description = "Return your claimed item to the queue and clear any pending proposal."
	case "queue-complete":
		properties["outcome"] = map[string]any{"type": "string", "enum": []string{"resolved", "consulted", "no_action"}}
		properties["approval"] = map[string]any{"type": "string", "enum": []string{"reviewed", "skip-review"}, "description": toolclient.QueueApprovalInstructions}
		description = "Propose an outcome for an item you currently hold. " + toolclient.QueueApprovalInstructions
	}
	return schema, description + " Requires WORK_QUEUE." + readSource + retry
}
