package main

import (
	"context"
	"strings"
	"testing"
)

const (
	cliWorkspace = "44444444-4444-4444-8444-444444444444"
	cliThread    = "77777777-7777-4777-8777-777777777777"
	cliMilestone = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	cliStep      = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	cliRequest   = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	cliRevision  = "__________________________________________8"
)

func TestMilestoneUpdateCommandsValidateBeforeAnyProfile(t *testing.T) {
	profile := []string{"--profile-dir", t.TempDir()}
	full := []string{"--workspace", cliWorkspace, "--thread", cliThread, "--milestone", cliMilestone, "--step", cliStep, "--revision", cliRevision, "--request-id", cliRequest}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"unavailable file option", append([]string{"complete-milestone-step", "--file", "x.json", "--approval", "reviewed"}, full...), "option unavailable for this command: --file"},
		{"approval is mandatory", append([]string{"complete-milestone-step"}, full...), "approval"},
		{"approval value", append([]string{"complete-milestone-step", "--approval", "approved"}, full...), "approval"},
		{"complete takes no reason", append([]string{"complete-milestone-step", "--approval", "reviewed", "--reason", "x"}, full...), "option unavailable for this command: --reason"},
		{"reopen needs a reason", append([]string{"reopen-milestone-step", "--approval", "reviewed"}, full...), "Usage: syntra reopen-milestone-step"},
		{"missing step", []string{"complete-milestone-step", "--approval", "reviewed", "--workspace", cliWorkspace, "--thread", cliThread, "--milestone", cliMilestone, "--revision", cliRevision, "--request-id", cliRequest}, "Usage: syntra complete-milestone-step"},
		{"milestones needs a thread", []string{"milestones", "--workspace", cliWorkspace}, "Usage: syntra milestones"},
		{"milestones takes no approval", []string{"milestones", "--workspace", cliWorkspace, "--thread", cliThread, "--approval", "reviewed"}, "option unavailable for this command: --approval"},
		{"malformed revision", []string{"complete-milestone-step", "--approval", "reviewed", "--workspace", cliWorkspace, "--thread", cliThread, "--milestone", cliMilestone, "--step", cliStep, "--revision", "stale", "--request-id", cliRequest}, "expectedStepRevision"},
	}
	for _, test := range cases {
		err := run(context.Background(), append(test.args, profile...))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want %q", test.name, err, test.want)
		}
	}
	// A valid command reaches the profile load and fails there, never sending anything.
	err := run(context.Background(), append(append([]string{"reopen-milestone-step", "--approval", "skip-review", "--reason", "Regression"}, full...), profile...))
	if err == nil || strings.Contains(err.Error(), "Usage:") {
		t.Fatalf("a complete command must fail only at the missing profile: %v", err)
	}
}

func TestMilestoneUpdateHelpIsBilingual(t *testing.T) {
	for _, name := range []string{"milestones", "complete-milestone-step", "reopen-milestone-step"} {
		if helpEntries[name].purpose == "" || spanishHelp[name].purpose == "" || spanishHelp[name].output == "" || !isContentCommand(name) {
			t.Errorf("%s is not fully registered", name)
		}
		listed := false
		for _, n := range helpOrder {
			listed = listed || n == name
		}
		if !listed {
			t.Errorf("%s missing from the command list", name)
		}
	}
}
