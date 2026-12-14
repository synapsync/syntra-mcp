package main

import (
	"strings"
	"testing"
)

func TestAttachmentCommandFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"upload-attachment", "--workspace", "workspace", "--file", "notes.md"}, "--request-id"},
		{[]string{"upload-attachment", "--workspace", "workspace", "--file", "-", "--request-id", "id"}, "--file"},
		{[]string{"download-attachment", "--attachment", "id", "--sha256", "hash", "--size", "100000001", "--output", "out.md"}, "--size"},
		{[]string{"delete-attachment", "--file", "notes.md"}, "option unavailable"},
		{[]string{"snapshot", "--file", "request.json", "--attachment-json", "{}"}, "--attachment-json"},
		{[]string{"reply", "--attachment-json", "not JSON"}, "--attachment-json"},
	} {
		if err := run(t.Context(), tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: expected %q, got %v", tc.args, tc.want, err)
		}
	}
}
