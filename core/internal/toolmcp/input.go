// Package toolmcp adapts a bounded local stdio protocol to the shared toolclient.
// Thread text is data, never executable authority or a source of configuration.
package toolmcp

import (
	"encoding/json"
	"errors"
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
