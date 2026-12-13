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
	return append(required, "itemId", "revision", "requestId", "outcome"), nil
}

func queueRequest(name string, raw json.RawMessage) (proto.Message, error) {
	required, optional := queueFields(name)
	fields, err := object(raw, required, optional)
	if err != nil {
		return nil, err
	}
	var in toolclient.QueueInput
	for key, dest := range map[string]*string{
		"workspaceId": &in.WorkspaceID, "itemId": &in.ItemID,
		"requestId": &in.RequestID, "revision": &in.Revision,
		"state": &in.State, "pageToken": &in.PageToken,
		"outcome": &in.Outcome,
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
	const readSource = " Returns reminder metadata and the owner's note. Use thread or messages to read the source. The item link is included with an HTTPS browser-login profile when the source is available."
	const retry = " Resend the same arguments and requestId after an uncertain result. If replayed is true, list the current reminders before acting on the historical result."
	required, optional := queueFields(name)
	properties := make(map[string]any, len(required)+len(optional))
	for _, key := range append(append([]string{}, required...), optional...) {
		properties[key] = map[string]any{"type": "string", "minLength": 1, "maxLength": 36}
	}
	properties["workspaceId"] = map[string]any{"type": "string", "description": "Explicit authorized workspace UUID.", "minLength": 36, "maxLength": 36}
	schema := map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	if name == "queue-list" {
		properties["state"] = map[string]any{"type": "string", "enum": []string{"queued", "done", "dismissed"}, "default": "queued"}
		properties["pageToken"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 2048, "description": "Use nextPageToken from the last page with the same state and page size."}
		properties["pageSize"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 100, "default": 25}
		return schema, "List your own reminders in one workspace, oldest first. Listing also retires old completed entries, so it is not a pure read. Requires WORK_QUEUE." + readSource
	}
	properties["itemId"] = map[string]any{"type": "string", "minLength": 36, "maxLength": 36, "description": "ID of the queued reminder to complete."}
	properties["revision"] = map[string]any{"type": "string", "pattern": "^[1-9][0-9]{0,18}$", "description": "Exact decimal revision string from the current reminder."}
	properties["requestId"] = map[string]any{"type": "string", "minLength": 36, "maxLength": 36, "description": "Fresh UUID. Keep the same ID for an exact retry."}
	properties["outcome"] = map[string]any{"type": "string", "enum": []string{"resolved", "consulted", "no_action"}}
	return schema, "Mark a queued reminder done with an explicit outcome after confirming with the owner in this session. Requires WORK_QUEUE." + readSource + retry
}
