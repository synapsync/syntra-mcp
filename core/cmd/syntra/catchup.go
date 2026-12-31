package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
)

type catchUpReader interface {
	GetThreadCatchUp(context.Context, *v1.GetThreadCatchUpRequest) (*v1.GetThreadCatchUpResponse, error)
}

func showCatchUp(ctx context.Context, w io.Writer, reader catchUpReader, request *v1.GetThreadCatchUpRequest, asJSON bool) error {
	brief, err := reader.GetThreadCatchUp(ctx, request)
	if err != nil {
		return err
	}
	if asJSON {
		raw, err := toolclient.MarshalToolResult(brief)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(raw))
		return err
	}
	return writeCatchUpText(w, brief)
}

func writeCatchUpText(w io.Writer, brief *v1.GetThreadCatchUpResponse) error {
	var out strings.Builder
	fmt.Fprintln(&out, "What is expected of you")
	if brief.GetNothingExpected() {
		fmt.Fprintln(&out, "  Informative only. Nothing is expected of you.")
	}
	for _, item := range brief.GetExpectedFromYou() {
		switch citation := item.GetCitation().(type) {
		case *v1.CatchUpExpectedItem_MessageId:
			fmt.Fprintf(&out, "  - %s [message_id: %s]\n", plainLine(item.GetSummary()), plainLine(citation.MessageId))
		case *v1.CatchUpExpectedItem_MilestoneId:
			fmt.Fprintf(&out, "  - %s [milestone_id: %s]\n", plainLine(item.GetSummary()), plainLine(citation.MilestoneId))
		case *v1.CatchUpExpectedItem_BranchThreadId:
			fmt.Fprintf(&out, "  - %s [branch_thread_id: %s]\n", plainLine(item.GetSummary()), plainLine(citation.BranchThreadId))
		}
	}

	fmt.Fprintf(&out, "\nCurrent decisions (%d total)\n", brief.GetTotalCurrentDecisions())
	for _, decision := range brief.GetDecisions() {
		fmt.Fprintf(&out, "  - %s [message_id: %s]\n", plainLine(decision.GetStatement()), plainLine(decision.GetSourceMessageId()))
	}

	fmt.Fprintln(&out, "\nActive milestones and relevant branches")
	if len(brief.GetMilestones()) == 0 && len(brief.GetBranches()) == 0 {
		fmt.Fprintln(&out, "  No active milestones or relevant branches.")
	}
	for _, milestone := range brief.GetMilestones() {
		fmt.Fprintf(&out, "  - %s (%d/%d steps) [milestone_id: %s]\n",
			plainLine(milestone.GetName()), milestone.GetCompletedSteps(), milestone.GetTotalSteps(), plainLine(milestone.GetMilestoneId()))
		if step := milestone.GetNextStepTitle(); step != "" {
			fmt.Fprintf(&out, "    Next step: %s\n", plainLine(step))
		}
	}
	for _, branch := range brief.GetBranches() {
		state := strings.ToLower(strings.TrimPrefix(branch.GetState().String(), "THREAD_BRANCH_STATE_"))
		fmt.Fprintf(&out, "  - %s (%s) [branch_thread_id: %s]\n", plainLine(branch.GetTitle()), state, plainLine(branch.GetBranchThreadId()))
		if synthesis := branch.GetSynthesis(); synthesis != "" {
			fmt.Fprintf(&out, "    Synthesis: %s\n", plainLine(synthesis))
		}
	}
	_, err := io.WriteString(w, out.String())
	return err
}
