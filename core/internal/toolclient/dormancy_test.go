package toolclient

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

func TestParseThreadDormancy(t *testing.T) {
	cases := []struct {
		in      string
		want    v1.ThreadDormancyFilter
		wantErr bool
	}{
		{"", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED, false},
		{"all", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED, false},
		{"active", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_ACTIVE_ONLY, false},
		{"dormant", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY, false},
		{"inactive", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED, true},
		{"open", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED, true},
		{"ACTIVE", v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED, true},
	}
	for _, tc := range cases {
		got, err := ParseThreadDormancy(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseThreadDormancy(%q) error = %v, wantErr %t", tc.in, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("ParseThreadDormancy(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestThreadsDormancyFilterAndOutputFields(t *testing.T) {
	a, f, _, _ := setupContent(t)
	ctx := context.Background()
	activityAt := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	var seen []v1.ThreadDormancyFilter
	f.mu.Lock()
	f.listThreads = func(req *v1.ListThreadsRequest) (*connect.Response[v1.ListThreadsResponse], error) {
		seen = append(seen, req.Dormancy)
		return connect.NewResponse(&v1.ListThreadsResponse{Threads: []*v1.Thread{{
			Id:                        threadID,
			WorkspaceId:               workspaceID,
			Title:                     "Quiet thread",
			State:                     v1.ThreadState_THREAD_STATE_OPEN,
			Dormant:                   true,
			LastWorkActivityAt:        timestamppb.New(activityAt),
			PendingMilestoneStepCount: 2,
			OpenBranchCount:           1,
		}}}), nil
	}
	f.mu.Unlock()

	rows, err := a.Threads(ctx, workspaceID, v1.ThreadVisibility_THREAD_VISIBILITY_PUBLISHED, v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_ACTIVE_ONLY)
	if err != nil || len(rows) != 1 {
		t.Fatalf("active filter failed: %v", err)
	}
	if _, err := a.Threads(ctx, workspaceID, v1.ThreadVisibility_THREAD_VISIBILITY_PUBLISHED, v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY); err != nil {
		t.Fatalf("dormant filter failed: %v", err)
	}
	if _, err := a.Threads(ctx, workspaceID, v1.ThreadVisibility_THREAD_VISIBILITY_PUBLISHED); err != nil {
		t.Fatalf("default filter failed: %v", err)
	}
	if _, err := a.Threads(ctx, workspaceID, v1.ThreadVisibility_THREAD_VISIBILITY_PUBLISHED, v1.ThreadDormancyFilter(99)); err == nil {
		t.Fatal("invalid dormancy enum accepted")
	}

	wantSeen := []v1.ThreadDormancyFilter{
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_ACTIVE_ONLY,
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_DORMANT_ONLY,
		v1.ThreadDormancyFilter_THREAD_DORMANCY_FILTER_UNSPECIFIED,
	}
	if len(seen) != len(wantSeen) {
		t.Fatalf("recorded %d ListThreads calls, want %d", len(seen), len(wantSeen))
	}
	for i, want := range wantSeen {
		if seen[i] != want {
			t.Fatalf("call %d dormancy = %v, want %v", i, seen[i], want)
		}
	}

	rawThread, err := MarshalToolResult(&v1.ListThreadsResponse{Threads: rows})
	if err != nil {
		t.Fatal(err)
	}
	var threadPayload map[string]any
	if err := json.Unmarshal(rawThread, &threadPayload); err != nil {
		t.Fatal(err)
	}
	list := threadPayload["threads"].([]any)
	item := list[0].(map[string]any)
	if item["dormant"] != true {
		t.Fatalf("missing dormant=true in %s", rawThread)
	}
	if item["lastWorkActivityAt"] != "2026-11-01T10:00:00Z" {
		t.Fatalf("unexpected lastWorkActivityAt in %s", rawThread)
	}
	if item["pendingMilestoneStepCount"] != float64(2) || item["openBranchCount"] != float64(1) {
		t.Fatalf("missing protection counts in %s", rawThread)
	}

	days := uint32(30)
	rawProject, err := MarshalToolResult(&v1.ListProjectsResponse{Projects: []*v1.Project{{
		Id:                 projectID,
		WorkspaceId:        workspaceID,
		Name:               "Core",
		DormantAfterDays:   &days,
		DormantThreadCount: 4,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var projectPayload map[string]any
	if err := json.Unmarshal(rawProject, &projectPayload); err != nil {
		t.Fatal(err)
	}
	proj := projectPayload["projects"].([]any)[0].(map[string]any)
	if proj["dormantAfterDays"] != float64(30) || proj["dormantThreadCount"] != "4" {
		t.Fatalf("missing project dormancy fields in %s", rawProject)
	}
}
