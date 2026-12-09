package toolmcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
)

const updateArgs = `"workspaceId":"44444444-4444-4444-8444-444444444444","threadId":"77777777-7777-4777-8777-777777777777","milestoneId":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","stepId":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","requestId":"cccccccc-cccc-4ccc-8ccc-cccccccccccc"`

func TestMilestoneUpdateToolSchemas(t *testing.T) {
	for name, want := range map[string]struct {
		readOnly bool
		required []string
	}{
		"milestones":              {true, []string{"workspaceId", "threadId"}},
		"complete-milestone-step": {false, []string{"workspaceId", "threadId", "milestoneId", "stepId", "requestId", "expectedStepRevision", "approval"}},
		"reopen-milestone-step":   {false, []string{"workspaceId", "threadId", "milestoneId", "stepId", "requestId", "expectedMilestoneRevision", "reason", "approval"}},
	} {
		if !slices.Contains(toolNames, name) {
			t.Fatalf("%s is not registered", name)
		}
		tool := toolDefinition(name)
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Required             []string                  `json:"required"`
			Properties           map[string]map[string]any `json:"properties"`
			AdditionalProperties bool                      `json:"additionalProperties"`
		}
		if json.Unmarshal(raw, &schema) != nil || schema.AdditionalProperties {
			t.Fatalf("%s schema must reject extra keys", name)
		}
		slices.Sort(schema.Required)
		wantRequired := slices.Clone(want.required)
		slices.Sort(wantRequired)
		if !slices.Equal(schema.Required, wantRequired) {
			t.Fatalf("%s required %v, want %v", name, schema.Required, wantRequired)
		}
		if tool.Annotations.ReadOnlyHint != want.readOnly || readOnlyTool(name) != want.readOnly {
			t.Fatalf("%s read-only hint is wrong", name)
		}
		if !want.readOnly {
			enum, _ := json.Marshal(schema.Properties["approval"]["enum"])
			if string(enum) != `["reviewed","skip-review"]` || !strings.Contains(tool.Description, "PUBLISH_MILESTONE") || !strings.Contains(tool.Description, "skip-review only if") {
				t.Fatalf("%s approval contract: %s", name, enum)
			}
		}
	}
}

func TestMilestoneUpdateArgumentDecoding(t *testing.T) {
	rev := `"__________________________________________8"`
	good := map[string]string{
		"milestones":              `{"workspaceId":"44444444-4444-4444-8444-444444444444","threadId":"77777777-7777-4777-8777-777777777777"}`,
		"complete-milestone-step": `{` + updateArgs + `,"expectedStepRevision":` + rev + `,"approval":"reviewed"}`,
		"reopen-milestone-step":   `{` + updateArgs + `,"expectedMilestoneRevision":` + rev + `,"reason":"Regression found","approval":"skip-review"}`,
	}
	for name, raw := range good {
		args, err := decodeArgs(name, json.RawMessage(raw))
		if err != nil || args.workspace == "" || args.thread == "" {
			t.Fatalf("%s: %v", name, err)
		}
		if name != "milestones" && (args.milestone == "" || args.step == "" || args.revision == "" || args.requestID == "") {
			t.Fatalf("%s lost a field: %+v", name, args)
		}
		if name == "reopen-milestone-step" && args.reason != "Regression found" {
			t.Fatal("reason lost")
		}
	}
	bad := map[string][]string{
		"milestones":              {`{"workspaceId":"44444444-4444-4444-8444-444444444444"}`, `{"workspaceId":"a","threadId":"b","extra":1}`},
		"complete-milestone-step": {`{` + updateArgs + `,"expectedStepRevision":` + rev + `}`, `{` + updateArgs + `,"expectedStepRevision":` + rev + `,"approval":"approved"}`, `{` + updateArgs + `,"expectedStepRevision":"stale","approval":"reviewed"}`, `{` + updateArgs + `,"expectedStepRevision":` + rev + `,"approval":"reviewed","reason":"x"}`},
		"reopen-milestone-step":   {`{` + updateArgs + `,"expectedMilestoneRevision":` + rev + `,"approval":"reviewed"}`, `{` + updateArgs + `,"expectedMilestoneRevision":` + rev + `,"reason":"  ","approval":"reviewed"}`},
	}
	for name, cases := range bad {
		for _, raw := range cases {
			args, err := decodeArgs(name, json.RawMessage(raw))
			if err == nil {
				// Field-level validation also runs in the shared client before any send.
				err = validateDecoded(name, args)
			}
			if err == nil {
				t.Errorf("%s accepted %s", name, raw)
			}
		}
	}
}

// validateDecoded applies the shared client validation the handler runs before sending.
func validateDecoded(name string, a arguments) error {
	switch name {
	case "milestones":
		return toolclient.ValidateMilestoneListInput(a.workspace, a.thread)
	case "complete-milestone-step":
		return toolclient.ValidateCompleteStepRequest(&v1.CompleteMilestoneStepFromToolRequest{
			WorkspaceId: a.workspace, ThreadId: a.thread, MilestoneId: a.milestone, StepId: a.step, RequestId: a.requestID,
			ExpectedStepRevision: a.revision, OutboundApproval: a.approval})
	case "reopen-milestone-step":
		return toolclient.ValidateReopenStepRequest(&v1.ReopenMilestoneStepFromToolRequest{
			WorkspaceId: a.workspace, ThreadId: a.thread, MilestoneId: a.milestone, StepId: a.step, RequestId: a.requestID,
			ExpectedMilestoneRevision: a.revision, Reason: a.reason, OutboundApproval: a.approval})
	}
	return nil
}
