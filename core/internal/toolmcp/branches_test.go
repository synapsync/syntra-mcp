package toolmcp

import (
	"encoding/json"
	"testing"
)

func TestBranchesArgumentsAreExactAndReadOnly(t *testing.T) {
	a, err := decodeArgs("branches", json.RawMessage(`{"workspaceId":"workspace","threadId":"thread"}`))
	if err != nil || a.workspace != "workspace" || a.thread != "thread" {
		t.Fatalf("valid arguments rejected: %v", err)
	}
	for name, bad := range map[string]string{
		"missing thread": `{"workspaceId":"workspace"}`,
		"unknown key":    `{"workspaceId":"workspace","threadId":"thread","title":"x"}`,
		"empty text":     `{"workspaceId":"workspace","threadId":""}`,
	} {
		if _, err := decodeArgs("branches", json.RawMessage(bad)); err == nil {
			t.Fatalf("%s: accepted invalid arguments", name)
		}
	}
	tool := toolDefinition("branches")
	if !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
		t.Fatal("branches must be a read-only tool")
	}
}
