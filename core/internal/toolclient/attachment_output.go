package toolclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"

	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
)

// marshalAttachmentRead uses copyable descriptors on read surfaces. Mutation
// output and private journals keep the exact Protobuf JSON preimage.
func marshalAttachmentRead(m proto.Message) ([]byte, error) {
	raw, err := MarshalPublicResult(m)
	if err != nil {
		return nil, err
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err = decoder.Decode(&value); err != nil {
		return nil, err
	}
	changed, err := renderAttachmentMetadata(value)
	if err != nil {
		return nil, err
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(value)
}

func renderAttachmentMetadata(value any) (bool, error) {
	changed := false
	var children []any
	switch fields := value.(type) {
	case map[string]any:
		for key, child := range fields {
			if key != "attachments" {
				children = append(children, child)
				continue
			}
			list, ok := child.([]any)
			if !ok {
				return false, ErrAttachmentIntegrity
			}
			for _, item := range list {
				d, ok := item.(map[string]any)
				if !ok {
					return false, ErrAttachmentIntegrity
				}
				b64, _ := d["sha256"].(string)
				hash, err := base64.StdEncoding.DecodeString(b64)
				if err != nil || len(hash) != sha256.Size {
					return false, ErrAttachmentIntegrity
				}
				d["sha256"] = hex.EncodeToString(hash)
				d["detected_mime"] = d["detectedMime"]
				delete(d, "detectedMime")
				size, ok := d["sizeBytes"].(json.Number)
				if !ok {
					return false, ErrAttachmentIntegrity
				}
				d["size_bytes"] = size
				delete(d, "sizeBytes")
				changed = true
			}
		}
	case []any:
		children = fields
	}
	for _, child := range children {
		rendered, err := renderAttachmentMetadata(child)
		if err != nil {
			return false, err
		}
		changed = changed || rendered
	}
	return changed, nil
}

func MarshalToolResult(m proto.Message) ([]byte, error) {
	if _, ok := m.(*v1.ListMessagesResponse); ok {
		return marshalAttachmentRead(m)
	}
	return MarshalPublicResult(m)
}

// AddResultLinks enriches only thread and published-message read output, after rendering
// attachment descriptors. Raw JSON values preserve existing field encodings.
func AddResultLinks(profile Profile, message proto.Message, raw []byte) ([]byte, string, error) {
	if err := ValidateLinkOrigin(profile); err != nil {
		return raw, err.Error(), nil
	}
	add := func(fields map[string]json.RawMessage, isMessage bool) {
		if !isMessage && string(fields["state"]) == `"THREAD_STATE_PENDING"` {
			return
		}
		var workspaceID, threadID, messageID string
		_ = json.Unmarshal(fields["workspaceId"], &workspaceID)
		if isMessage {
			_ = json.Unmarshal(fields["threadId"], &threadID)
			_ = json.Unmarshal(fields["id"], &messageID)
			if messageID == "" {
				return
			}
		} else {
			_ = json.Unmarshal(fields["id"], &threadID)
		}
		if link, err := BuildLink(profile, workspaceID, threadID, messageID); err == nil {
			fields["link"], _ = json.Marshal(link)
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, "", err
	}
	var key string
	switch message.(type) {
	case *v1.Thread:
		add(fields, false)
	case *v1.ListThreadsResponse:
		key = "threads"
	case *v1.ListMessagesResponse:
		key = "messages"
	}
	if key != "" {
		entries, exists := fields[key]
		if !exists {
			return raw, "", nil
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(entries, &rows); err != nil {
			return nil, "", err
		}
		for _, row := range rows {
			add(row, key == "messages")
		}
		updated, err := marshalLinkOutput(rows)
		if err != nil {
			return nil, "", err
		}
		fields[key] = updated
	}
	enriched, err := marshalLinkOutput(fields)
	return enriched, "", err
}

func marshalLinkOutput(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}
