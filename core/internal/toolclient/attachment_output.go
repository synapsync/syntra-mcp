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
