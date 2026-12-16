package toolmcp

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/testsupport"
)

func TestThreadsDormancySchemaAndArgs(t *testing.T) {
	tool := toolDefinition("threads")
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	props := schema["properties"].(map[string]any)
	dormancyProp, ok := props["dormancy"].(map[string]any)
	if !ok {
		t.Fatalf("threads schema missing dormancy property: %s", raw)
	}
	if dormancyProp["default"] != "all" {
		t.Fatalf("unexpected default dormancy: %v", dormancyProp["default"])
	}

	for _, valid := range []string{
		`{"workspaceId":"` + workspaceID + `"}`,
		`{"workspaceId":"` + workspaceID + `","dormancy":"active"}`,
		`{"workspaceId":"` + workspaceID + `","dormancy":"dormant"}`,
		`{"workspaceId":"` + workspaceID + `","dormancy":"all"}`,
	} {
		if _, err := decodeArgs("threads", json.RawMessage(valid)); err != nil {
			t.Fatalf("valid threads args %s rejected: %v", valid, err)
		}
	}
	for name, bad := range map[string]string{
		"empty":   `{"workspaceId":"` + workspaceID + `","dormancy":""}`,
		"invalid": `{"workspaceId":"` + workspaceID + `","dormancy":"paused"}`,
		"number":  `{"workspaceId":"` + workspaceID + `","dormancy":14}`,
	} {
		if _, err := decodeArgs("threads", json.RawMessage(bad)); err == nil {
			t.Fatalf("%s: invalid dormancy args accepted", name)
		}
	}
	if _, err := decodeArgs("projects", json.RawMessage(`{"workspaceId":"`+workspaceID+`","dormancy":"active"}`)); err == nil {
		t.Fatal("projects accepted dormancy argument")
	}
}

func TestDormancyFilterAndFieldsInCLIAndMCP(t *testing.T) {
	f := fixture(t)
	activityAt := time.Date(2026, 11, 10, 8, 30, 0, 0, time.UTC)

	var seen []v1.ThreadDormancyFilter
	f.api.mu.Lock()
	f.api.listThreads = func(req *v1.ListThreadsRequest) (*connect.Response[v1.ListThreadsResponse], error) {
		seen = append(seen, req.Dormancy)
		return connect.NewResponse(&v1.ListThreadsResponse{Threads: []*v1.Thread{{
			Id:                        threadID,
			WorkspaceId:               req.WorkspaceId,
			Title:                     "Dormant candidate",
			State:                     v1.ThreadState_THREAD_STATE_OPEN,
			Dormant:                   req.Dormancy == v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY,
			LastWorkActivityAt:        timestamppb.New(activityAt),
			PendingMilestoneStepCount: 3,
			OpenBranchCount:           2,
		}}}), nil
	}
	f.api.getThread = func(req *v1.GetThreadRequest) (*connect.Response[v1.GetThreadResponse], error) {
		return connect.NewResponse(&v1.GetThreadResponse{Thread: &v1.Thread{
			Id:                        req.ThreadId,
			WorkspaceId:               req.WorkspaceId,
			Title:                     "Dormant candidate",
			State:                     v1.ThreadState_THREAD_STATE_OPEN,
			Revision:                  revision(1),
			Dormant:                   true,
			LastWorkActivityAt:        timestamppb.New(activityAt),
			PendingMilestoneStepCount: 1,
			OpenBranchCount:           2,
		}}), nil
	}
	days := uint32(14)
	f.api.listProjects = func(req *v1.ListProjectsRequest) (*connect.Response[v1.ListProjectsResponse], error) {
		return connect.NewResponse(&v1.ListProjectsResponse{Projects: []*v1.Project{{
			Id:                 projectID,
			WorkspaceId:        req.WorkspaceId,
			Name:               "Platform",
			DormantAfterDays:   &days,
			DormantThreadCount: 5,
		}}}), nil
	}
	f.api.mu.Unlock()

	p := spawn(t, f)
	p.init(t)

	for _, dormancy := range []string{"active", "dormant", "all"} {
		res := string(toolResult(t, p.call(t, "threads", map[string]any{"workspaceId": workspaceID, "dormancy": dormancy}), false))
		if dormancy == "dormant" && !strings.Contains(res, `"dormant":true`) {
			t.Fatalf("MCP dormant threads output missing dormant=true: %s", res)
		}
		if !strings.Contains(res, `"lastWorkActivityAt":"2026-11-10T08:30:00Z"`) ||
			!strings.Contains(res, `"pendingMilestoneStepCount":3`) ||
			!strings.Contains(res, `"openBranchCount":2`) {
			t.Fatalf("MCP threads output missing dormancy fields: %s", res)
		}
	}

	threadRes := string(toolResult(t, p.call(t, "thread", map[string]any{"workspaceId": workspaceID, "threadId": threadID}), false))
	for _, want := range []string{`"dormant":true`, `"lastWorkActivityAt":"2026-11-10T08:30:00Z"`, `"pendingMilestoneStepCount":1`, `"openBranchCount":2`} {
		if !strings.Contains(threadRes, want) {
			t.Fatalf("MCP thread output missing %s: %s", want, threadRes)
		}
	}

	projRes := string(toolResult(t, p.call(t, "projects", map[string]any{"workspaceId": workspaceID}), false))
	for _, want := range []string{`"dormantAfterDays":14`, `"dormantThreadCount":"5"`} {
		if !strings.Contains(projRes, want) {
			t.Fatalf("MCP projects output missing %s: %s", want, projRes)
		}
	}

	cli := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(f.binary, append(args, "--profile-dir", f.dir)...)
		cmd.Env = testsupport.FixtureCLIEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cli %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}

	cliDormant := cli("threads", "--workspace", workspaceID, "--dormancy", "dormant")
	for _, want := range []string{`"dormant":true`, `"lastWorkActivityAt":"2026-11-10T08:30:00Z"`, `"pendingMilestoneStepCount":3`, `"openBranchCount":2`} {
		if !strings.Contains(cliDormant, want) {
			t.Fatalf("CLI threads --dormancy dormant missing %s: %s", want, cliDormant)
		}
	}
	cliText := cli("threads", "--workspace", workspaceID, "--dormancy", "dormant", "--format", "text")
	if !strings.Contains(cliText, "dormant") {
		t.Fatalf("CLI threads --format text missing dormant state: %s", cliText)
	}
	cliProjects := cli("projects", "--workspace", workspaceID)
	for _, want := range []string{`"dormantAfterDays":14`, `"dormantThreadCount":"5"`} {
		if !strings.Contains(cliProjects, want) {
			t.Fatalf("CLI projects missing %s: %s", want, cliProjects)
		}
	}

	wantSeen := []v1.ThreadDormancyFilter{
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_ACTIVE_ONLY,
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY,
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED,
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY,
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY,
	}
	if len(seen) != len(wantSeen) {
		t.Fatalf("got %d ListThreads calls, want %d", len(seen), len(wantSeen))
	}
	for i, want := range wantSeen {
		if seen[i] != want {
			t.Fatalf("call %d dormancy = %v, want %v", i, seen[i], want)
		}
	}
}
