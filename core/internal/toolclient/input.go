package toolclient

import (
	"encoding/json"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"
	v1 "syntra.local/mcp/gen/syntra/v1"
	ci "syntra.local/mcp/internal/contentintegrity"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

// ReadContentInputWithCorrections reports client-side corrections without changing
// the strict server decoder or the canonical authored-content encoding.
func ReadContentInputWithCorrections(r io.Reader, target proto.Message, report func(string)) error {
	b, e := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if e != nil || len(b) > maxResponseBytes {
		return ci.ErrWire
	}
	return decodeClientContent(b, target, report)
}

// rejectDuplicates validates raw bytes before any lossy JSON map conversion.
func rejectDuplicates(b []byte, target proto.Message) error {
	if ValidateRawObject(b, maxResponseBytes) == nil {
		return nil
	}
	if json.Valid(b) {
		if err := diagnoseJSON(b, target.ProtoReflect().Descriptor(), "request"); err != nil {
			return err
		}
	}
	return ci.ErrWire
}

// normalizeRoot only moves the recognized concurrency field. Ambiguous
// placement fails closed; authored content itself is never interpreted here.
func normalizeRoot(b []byte, report func(string)) ([]byte, error) {
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil {
		return nil, ci.ErrWire
	}
	var content map[string]json.RawMessage
	if _, sent := root["summary"]; sent {
		return nil, actionable.New(actionable.MessageHasNoTitle)
	}
	if json.Unmarshal(root["content"], &content) != nil || content == nil {
		return b, nil
	}
	if _, sent := content["summary"]; sent {
		return nil, actionable.New(actionable.MessageHasNoTitle)
	}
	const key = "expectedThreadRevision"
	revision, exists := content[key]
	if !exists {
		return b, nil
	}
	if _, exists = root[key]; exists {
		return nil, fmt.Errorf("%w: duplicate %s in content and top level", ci.ErrWire, key)
	}
	root[key] = revision
	delete(content, key)
	if report != nil {
		report("moved content." + key + " to top level")
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, ci.ErrWire
	}
	root["content"] = raw
	raw, err = json.Marshal(root)
	if err != nil {
		return nil, ci.ErrWire
	}
	return raw, nil
}

func decodeClientContent(b []byte, target proto.Message, report func(string)) error {
	switch q := target.(type) {
	case *v1.PublishMilestoneFromToolRequest:
		return decodeMilestoneInput(b, q)
	case *v1.SendContentRequest:
		if err := rejectDuplicates(b, target); err != nil {
			return err
		}
		var err error
		b, err = normalizeRoot(b, report)
		if err != nil {
			return err
		}
	}
	if err := ci.DecodeStrictJSON(b, target); err != nil {
		if detail := diagnoseJSON(b, target.ProtoReflect().Descriptor(), "request"); detail != nil {
			return detail
		}
		return err
	}
	if q, ok := target.(*v1.SendContentRequest); ok && q.Content != nil {
		if err := checkSendPlaceholders(q); err != nil {
			return err
		}
	}
	return nil
}
