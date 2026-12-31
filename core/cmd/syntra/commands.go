package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	ci "syntra.local/mcp/internal/contentintegrity"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
)

func isContentCommand(c string) bool {
	switch c {
	case "workspaces", "projects", "teams", "members", "resolve", "reply", "publish", "publish-milestone", "milestones", "complete-milestone-step", "reopen-milestone-step", "retry", "snapshot", "threads", "thread", "messages", "ancestry", "branches", "references", "catch-up", "edit-message", "close-thread", "add-participant", "create-branch", "fork", "decisions", "record-decision", "withdraw-decision", "upload-attachment", "delete-attachment", "download-attachment":
		return true
	}
	return toolclient.IsQueueCommand(c)
}

func runContent(parent context.Context, args []string) error {
	if args[0] == "decisions" && len(args) > 1 && args[1] == "instructions" {
		return printDecisionInstructions(args[2:])
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("profile-dir", "", "private shared profile directory")
	api := f.String("api", "", "exact retained API origin")
	deadline := time.Minute
	if args[0] == "upload-attachment" || args[0] == "download-attachment" {
		deadline = 2 * time.Minute
	}
	timeout := f.Duration("timeout", deadline, "operation deadline")
	template := f.String("template", "", "new or reply template")
	contextFile := f.String("context-file", "", "Markdown file or - for stdin")
	file := f.String("file", "", "strict bounded request JSON file, or - for stdin")
	approval := f.String("approval", "", "outbound authorization: reviewed or skip-review")
	base := f.String("base", "", "retained request ID anchoring exact CAS/preimage")
	request := f.String("request", "", "retained request UUID for retry")
	workspace := f.String("workspace", "", "workspace ID or resolve name")
	project := f.String("project", "", "project ID or resolve name")
	team := f.String("team", "", "project team name or ID for resolve")
	recipient := f.String("recipient", "", "recipient for resolve: a person by name, @username or ID, or a team of the project")
	recipients := f.String("recipients", "", "comma-separated people (names, @usernames or IDs; at most 10) for resolve")
	asTeam := f.Bool("as-team", false, "resolve: address the whole selected --team")
	thread := f.String("thread", "", "thread ID")
	revision := f.String("revision", "", "exact revision of the target thread or published message")
	reason := f.String("reason", "", "close-thread, record-decision or withdraw-decision: reason")
	link := f.String("link", "", "Syntra thread or message link")
	format := f.String("format", "json", "threads or references: json (default) or text")
	dormancy := f.String("dormancy", "", "threads: active, dormant or all")
	direction := f.String("direction", "incoming", "references: incoming (default) or outgoing")
	limit := f.Int("limit", 0, "references: page size 1..100 (default 25)")
	cursor := f.String("cursor", "", "references: opaque nextPageToken from the previous page")
	jsonOutput := f.Bool("json", false, "emit structured JSON")
	var catchUpThread string
	var since *string
	if args[0] == "catch-up" {
		f.Func("since", "published message UUID to include as the start of the catch-up window", func(value string) error {
			since = &value
			return nil
		})
		// Accept the documented thread-first form and the usual flags-first form.
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			catchUpThread = args[1]
			args = append([]string{args[0]}, args[2:]...)
		}
	}
	var members, sourceMembers []string
	noSource := f.Bool("no-source-members", false, "fork: select no source participants")
	title := f.String("title", "", "fork: new thread title")
	forkVisibility := f.String("visibility", "", "fork: public or private")
	messageID := f.String("message", "", "published message UUID")
	milestoneID := f.String("milestone", "", "milestone UUID")
	stepID := f.String("step", "", "milestone step UUID")
	f.Func("member", "active workspace member UUID", func(value string) error {
		members = append(members, value)
		return nil
	})
	f.Func("source-member", "fork: explicitly retain a source participant UUID", func(value string) error {
		sourceMembers = append(sourceMembers, value)
		return nil
	})
	requestID := f.String("request-id", "", "fresh canonical UUID; resend it to retry")
	statement := f.String("statement", "", "record-decision: the decision in one line")
	decisionID := f.String("decision", "", "withdraw-decision: decision UUID")
	replaces := f.String("replaces", "", "record-decision: UUID of the current decision it replaces")
	query := f.String("query", "", "decisions: words to find in the statement or the reason")
	state := f.String("state", "", "queue-list: queued, done or dismissed; decisions: current, replaced, withdrawn or all")
	pageSize := f.Int("page-size", 0, "queue-list or decisions: page size up to 100")
	pageToken := f.String("page-token", "", "queue-list or decisions: nextPageToken from the previous page")
	itemID := f.String("item", "", "work queue item UUID")
	outcome := f.String("outcome", "", "queue-complete: resolved, consulted or no_action")
	attachmentID := f.String("attachment", "", "attachment UUID")
	sha := f.String("sha256", "", "expected lowercase SHA-256 from attachment metadata")
	size := f.Uint("size", 0, "expected stored size in bytes")
	output := f.String("output", "", "explicit new output file path")
	var uploads []toolclient.AttachmentDescriptor
	f.Func("attachment-json", "upload-attachment descriptor JSON (repeat in desired order)", func(value string) error {
		d, err := toolclient.DecodeUploadDescriptor([]byte(value))
		if err != nil || len(uploads) >= ci.MaxMessageAttachments {
			return errors.New("expected up to six staged descriptors")
		}
		uploads = append(uploads, d)
		return nil
	})
	if err := f.Parse(args[1:]); err != nil {
		if err.Error() == "flag provided but not defined: -summary" {
			return errors.New("messages have no title; put the message body in --context-file")
		}
		return optionError(args[0], err)
	}
	if args[0] == "catch-up" && catchUpThread == "" && f.NArg() == 1 {
		catchUpThread = f.Arg(0)
	} else if f.NArg() != 0 {
		return optionError(args[0], nil)
	}
	if *timeout <= 0 || *timeout > 10*time.Minute {
		return optionError(args[0], nil)
	}
	allowed := map[string]bool{"profile-dir": true, "api": true, "timeout": true}
	switch args[0] {
	case "workspaces":
	// Account-wide listing accepts only common profile/origin/deadline options.
	case "projects", "members", "threads":
		allowed["workspace"] = true
		if args[0] == "threads" {
			allowed["format"] = true
			allowed["dormancy"] = true
		}
	case "teams":
		allowed["workspace"] = true
		allowed["project"] = true
	case "milestones":
		allowed["workspace"], allowed["thread"] = true, true
	case "complete-milestone-step", "reopen-milestone-step":
		for _, s := range []string{"workspace", "thread", "milestone", "step", "revision", "request-id"} {
			allowed[s] = true
		}
		if args[0] == "reopen-milestone-step" {
			allowed["reason"] = true
		}
	case "thread", "messages", "ancestry", "branches", "references":
		if args[0] == "messages" {
		}
		if args[0] == "references" {
			for _, s := range []string{"direction", "limit", "cursor", "json", "format"} {
				allowed[s] = true
			}
		}
		allowed["workspace"] = true
		allowed["thread"] = true
	case "catch-up":
		allowed["workspace"], allowed["since"], allowed["json"] = true, true, true
	case "resolve":
		for _, s := range []string{"workspace", "project", "team", "recipient", "recipients", "as-team"} {
			allowed[s] = true
		}
	case "retry":
		allowed["request"] = true
	case "publish-milestone":
		allowed["file"] = true
	case "fork":
		for _, s := range []string{"workspace", "thread", "message", "title", "member", "source-member", "no-source-members", "visibility", "request-id"} {
			allowed[s] = true
		}
	case "add-participant":
		for _, s := range []string{"workspace", "thread", "member", "request-id"} {
			allowed[s] = true
		}
	case "create-branch":
		for _, s := range []string{"workspace", "thread", "title", "member", "request-id"} {
			allowed[s] = true
		}
	case "decisions":
		for _, s := range []string{"workspace", "thread", "project", "state", "query", "page-size", "page-token"} {
			allowed[s] = true
		}
	case "record-decision":
		for _, s := range []string{"workspace", "thread", "message", "revision", "statement", "reason", "replaces", "request-id"} {
			allowed[s] = true
		}
	case "withdraw-decision":
		for _, s := range []string{"workspace", "thread", "decision", "reason", "request-id"} {
			allowed[s] = true
		}
	case "edit-message":
		for _, s := range []string{"workspace", "thread", "message", "context-file", "revision", "request-id"} {
			allowed[s] = true
		}
	case "close-thread":
		for _, s := range []string{"workspace", "thread", "revision", "reason", "request-id"} {
			allowed[s] = true
		}
	case "queue-list":
		for _, s := range []string{"workspace", "state", "page-size", "page-token"} {
			allowed[s] = true
		}
	case "queue-complete":
		for _, s := range []string{"workspace", "item", "revision", "request-id", "outcome"} {
			allowed[s] = true
		}
	case "upload-attachment":
		allowed["workspace"], allowed["file"], allowed["request-id"] = true, true, true
	case "delete-attachment":
		allowed["attachment"] = true
	case "download-attachment":
		for _, s := range []string{"attachment", "sha256", "size", "output"} {
			allowed[s] = true
		}
	case "reply":
		for _, s := range []string{"workspace", "thread", "message", "context-file", "attachment-json"} {
			allowed[s] = true
		}
	case "publish":
		for _, s := range []string{"file", "template", "workspace", "project", "thread", "message", "attachment-json"} {
			allowed[s] = true
		}
	default:
		allowed["file"] = true
		allowed["base"] = true
	}
	switch args[0] {
	case "thread", "messages", "ancestry", "branches", "references", "edit-message", "close-thread", "add-participant", "create-branch", "fork", "reply", "decisions", "record-decision", "withdraw-decision":
		allowed["link"] = true
	}
	requiresApproval := toolclient.OutboundApproval(args[0]) && *template == ""
	if requiresApproval {
		allowed["approval"] = true
	}
	invalid, empty := "", ""
	linkSet, idsSet := false, false
	messageSet := false
	limitSet, formatSet, directionSet, dormancySet := false, false, false, false
	f.Visit(func(x *flag.Flag) {
		linkSet = linkSet || x.Name == "link"
		idsSet = idsSet || x.Name == "workspace" || x.Name == "thread" || x.Name == "message"
		messageSet = messageSet || x.Name == "message"
		limitSet = limitSet || x.Name == "limit"
		formatSet = formatSet || x.Name == "format"
		directionSet = directionSet || x.Name == "direction"
		dormancySet = dormancySet || x.Name == "dormancy"
		if !allowed[x.Name] {
			invalid = x.Name
		}
		// An unset shell variable must not turn a replacement into a new decision or widen a read.
		if (args[0] == "decisions" || toolclient.IsDecisionWrite(args[0])) && x.Value.String() == "" {
			empty = x.Name
		}
	})
	if allowed["link"] && linkSet && idsSet {
		return fmt.Errorf("--link is mutually exclusive with --workspace, --thread and --message. %s", usage(args[0]))
	}
	if invalid != "" {
		return fmt.Errorf("option unavailable for this command: --%s. %s", invalid, usage(args[0]))
	}
	if empty != "" {
		return optionError(args[0], fmt.Errorf("flag needs an argument: -%s", empty))
	}
	if args[0] == "threads" && *format != "json" && *format != "text" {
		return errors.New("invalid --format: use json or text")
	}
	if args[0] == "threads" && dormancySet && strings.TrimSpace(*dormancy) == "" {
		return optionError(args[0], errors.New("invalid --dormancy: use active, dormant or all"))
	}
	dormancyFilter, err := toolclient.ParseThreadDormancy(*dormancy)
	if err != nil {
		return err
	}
	if args[0] == "references" {
		if *format != "json" && *format != "text" {
			return errors.New("invalid --format: use json or text")
		}
		if *jsonOutput && formatSet && *format == "text" {
			return errors.New("--json cannot be combined with --format text")
		}
		if limitSet && (*limit < 1 || *limit > 100) {
			return optionError(args[0], errors.New("--limit must be between 1 and 100"))
		}
		if directionSet && strings.TrimSpace(*direction) == "" {
			return optionError(args[0], errors.New("invalid --direction: use incoming or outgoing"))
		}
		if _, _, err := toolclient.ValidateReferencesOptions(toolclient.ReferencesOptions{
			Direction: *direction,
			Limit:     int32(*limit),
			Cursor:    *cursor,
		}); err != nil {
			return err
		}
		if !linkSet && (*workspace == "" || *thread == "") {
			return optionError(args[0], nil)
		}
	}
	if args[0] == "add-participant" && len(members) != 1 {
		return optionError(args[0], nil)
	}
	if args[0] == "create-branch" && (*title == "" || *requestID == "") {
		return optionError(args[0], nil)
	}
	if args[0] == "fork" && (*title == "" || (!linkSet && *messageID == "") || *requestID == "" || (*noSource && len(sourceMembers) != 0)) {
		return optionError(args[0], nil)
	}
	visibility, err := toolclient.ParseForkVisibility(*forkVisibility)
	if err != nil {
		return err
	}
	if messageSet && args[0] != "fork" && args[0] != "record-decision" {
		if args[0] == "publish" && *template != "reply" {
			return errors.New("--message requires --template reply for publish; in a request file use content.replyToMessageId")
		}
		if err := toolclient.ValidateReplyAnchor("--message", *thread, *messageID); err != nil {
			return err
		}
	}
	var catchUpRequest *v1.GetThreadCatchUpRequest
	if args[0] == "catch-up" {
		catchUpRequest = &v1.GetThreadCatchUpRequest{WorkspaceId: *workspace, ThreadId: catchUpThread, SinceMessageId: since}
		if err := toolclient.ValidateCatchUpRequest(catchUpRequest); err != nil {
			return fmt.Errorf("%w. %s", err, usage(args[0]))
		}
	}
	decisionQuery := func() toolclient.DecisionQuery {
		return toolclient.DecisionQuery{WorkspaceID: *workspace, ThreadID: *thread, ProjectID: *project,
			State: *state, Query: *query, PageSize: int32(*pageSize), PageToken: *pageToken}
	}
	switch args[0] {
	case "decisions":
		if *pageSize < 0 || *pageSize > toolclient.MaxDecisionPage || (linkSet && *project != "") || (!linkSet && *workspace == "") {
			return optionError(args[0], nil)
		}
		if !linkSet {
			if _, err := decisionQuery().Request(); err != nil {
				return fmt.Errorf("%w. %s", err, usage(args[0]))
			}
		}
	case "record-decision":
		if (!linkSet && (*workspace == "" || *thread == "" || *messageID == "")) || *revision == "" || *statement == "" || *requestID == "" {
			return optionError(args[0], nil)
		}
	case "withdraw-decision":
		if (!linkSet && (*workspace == "" || *thread == "")) || *decisionID == "" || *reason == "" || *requestID == "" {
			return optionError(args[0], nil)
		}
	case "edit-message":
		if (!linkSet && (*workspace == "" || *thread == "" || *messageID == "")) || *revision == "" || *requestID == "" || *contextFile == "" {
			return optionError(args[0], nil)
		}
	case "close-thread":
		if (!linkSet && (*workspace == "" || *thread == "")) || *revision == "" || *requestID == "" {
			return optionError(args[0], nil)
		}
	case "milestones":
		if *workspace == "" || *thread == "" {
			return optionError(args[0], nil)
		}
		if err := toolclient.ValidateMilestoneListInput(*workspace, *thread); err != nil {
			return err
		}
	case "complete-milestone-step", "reopen-milestone-step":
		if *workspace == "" || *thread == "" || *milestoneID == "" || *stepID == "" || *revision == "" || *requestID == "" || (args[0] == "reopen-milestone-step" && *reason == "") {
			return optionError(args[0], nil)
		}
		if args[0] == "complete-milestone-step" {
			if err := toolclient.ValidateCompleteStepRequest(&v1.CompleteMilestoneStepFromToolRequest{
				WorkspaceId: *workspace, ThreadId: *thread, MilestoneId: *milestoneID, StepId: *stepID,
				RequestId: *requestID, ExpectedStepRevision: *revision, OutboundApproval: *approval,
			}); err != nil {
				return err
			}
		} else if err := toolclient.ValidateReopenStepRequest(&v1.ReopenMilestoneStepFromToolRequest{
			WorkspaceId: *workspace, ThreadId: *thread, MilestoneId: *milestoneID, StepId: *stepID,
			RequestId: *requestID, ExpectedMilestoneRevision: *revision, Reason: *reason, OutboundApproval: *approval,
		}); err != nil {
			return err
		}
	case "upload-attachment":
		if *workspace == "" || *file == "" || *file == "-" || *requestID == "" {
			return optionError(args[0], nil)
		}
	case "delete-attachment":
		if *attachmentID == "" {
			return optionError(args[0], nil)
		}
	case "download-attachment":
		if *attachmentID == "" || *sha == "" || *size == 0 || *size > ci.MaxVideoAttachmentSize || *output == "" {
			return optionError(args[0], nil)
		}
	}
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	var target proto.Message
	switch args[0] {
	case "publish":
		if *template == "" {
			target = &v1.SendContentRequest{}
		} else if *file != "" || len(uploads) != 0 {
			return errors.New("--template cannot be combined with --file or --attachment-json")
		} else if err := toolclient.ValidateTemplateInput(*template, *workspace, *project, *thread); err != nil {
			return err
		}
	case "publish-milestone":
		if err := toolclient.ValidateOperationApproval(args[0], *approval); err != nil {
			return err
		}
		target = &v1.PublishMilestoneFromToolRequest{}
	case "snapshot":
		target = &v1.GetContentSnapshotRequest{}
	}
	if target != nil {
		if *file == "" {
			return errors.New("explicit --file required; use - for bounded stdin")
		}
		input, closeInput, err := openBoundedInput(*file, 1048576, "request")
		if err != nil {
			return err
		}
		defer closeInput()
		if err = readContentWithContext(ctx, input, target); err != nil {
			return err
		}
		if q, ok := target.(*v1.PublishMilestoneFromToolRequest); ok {
			q.OutboundApproval = *approval
		}
		if q, ok := target.(*v1.SendContentRequest); ok && len(uploads) > 0 {
			if err = toolclient.BindAttachments(q.Content, uploads); err != nil {
				return err
			}
		}
		if err = toolclient.ValidateLocalContentRequest(target, *base); err != nil {
			return err
		}
	}
	var replyOpts replyOptions
	loadReply := func() error {
		if err := toolclient.ValidateReplyRouting(*workspace, *thread); err != nil {
			return err
		}
		data, err := readReplyContext(ctx, *contextFile)
		if err != nil {
			return err
		}
		replyOpts = replyOptions{Workspace: *workspace, ThreadID: *thread, MessageID: *messageID, ContextMarkdown: string(data), Uploads: uploads}
		return toolclient.ValidateReplyInput(*workspace, *thread, replyOpts.ContextMarkdown)
	}
	if args[0] == "reply" {
		if *contextFile == "" {
			return errors.New("reply requires --context-file and either --link or --workspace and --thread")
		}
		if !linkSet {
			if err := loadReply(); err != nil {
				return err
			}
		}
	}
	if requiresApproval {
		if err := toolclient.ValidateOperationApproval(args[0], *approval); err != nil {
			return err
		}
	}
	var queueRequest proto.Message
	if toolclient.IsQueueCommand(args[0]) {
		if *pageSize < 0 || *pageSize > 100 {
			return optionError(args[0], errors.New("--page-size must be between 0 and 100"))
		}
		input := toolclient.QueueInput{
			WorkspaceID: *workspace, ItemID: *itemID,
			RequestID: *requestID, Revision: *revision, State: *state, PageSize: int32(*pageSize),
			PageToken: *pageToken, Outcome: *outcome,
		}
		var err error
		queueRequest, err = input.Request(args[0])
		if err != nil {
			return fmt.Errorf("%w. %s", err, usage(args[0]))
		}
	}
	if *dir == "" {
		resolved, e := toolclient.DefaultProfileDir()
		if e != nil {
			return e
		}
		*dir = resolved
	}
	store, e := toolclient.OpenStore(ctx, *dir)
	if e != nil {
		return toolclient.ProfileError(*dir, e)
	}
	defer store.Close()
	p, e := store.Load()
	if e != nil {
		if args[0] == "retry" {
			return store.RetryProfileError(*request, e)
		}
		return toolclient.ProfileError(*dir, e)
	}
	if *api != "" && *api != p.Config.APIOrigin {
		return errors.New("API override does not match retained profile origin")
	}
	client, e := toolclient.NewClient(p.Config.APIOrigin, nil)
	if e != nil {
		return e
	}
	if linkSet {
		ids, err := toolclient.ParseLink(*p, *link)
		if err == nil {
			ids, err = toolclient.ResolveLink(ctx, client, *p, ids)
		}
		if err != nil {
			return fmt.Errorf("%w. %s", err, usage(args[0]))
		}
		if (args[0] == "fork" || args[0] == "edit-message" || args[0] == "record-decision") && ids.MessageID == "" {
			return fmt.Errorf("%s requires a Syntra message link. %s", args[0], usage(args[0]))
		}
		*workspace, *thread, *messageID = ids.WorkspaceID, ids.ThreadID, ids.MessageID
		if args[0] == "reply" {
			if err := loadReply(); err != nil {
				return err
			}
		}
	}
	var app *toolclient.App
	if args[0] == "retry" || args[0] == "publish-milestone" || args[0] == "complete-milestone-step" || args[0] == "reopen-milestone-step" {
		app, e = toolclient.NewRetryApp(client, store)
	} else {
		app, e = toolclient.NewApp(ctx, client, store)
	}
	if e != nil {
		return e
	}
	if queueRequest != nil {
		raw, err := app.WorkQueue(ctx, queueRequest)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, string(raw))
		return err
	}
	if args[0] == "reply" {
		replyOpts.Account = p.AccountID
		return reply(ctx, app, replyOpts)
	}
	if args[0] == "publish" && *template != "" {
		if *template == "reply" {
			t, err := app.Thread(ctx, *workspace, *thread)
			if err != nil {
				return err
			}
			return printTemplate(*template, *workspace, *project, p.AccountID, t, *messageID)
		}
		return printTemplate(*template, *workspace, *project, p.AccountID, nil, "")
	}
	var result any
	var message proto.Message
	switch args[0] {
	case "upload-attachment":
		result, e = app.UploadAttachment(ctx, *workspace, *requestID, *file)
	case "delete-attachment":
		e = app.DeleteStagedAttachment(ctx, *attachmentID)
		result = map[string]any{"attachment_id": *attachmentID, "deleted": true}
	case "download-attachment":
		d := toolclient.AttachmentDescriptor{ID: *attachmentID, SHA256: *sha, SizeBytes: uint32(*size)}
		e = app.DownloadAttachment(ctx, d, *output)
		result = map[string]any{"descriptor": d, "saved_path": *output}
	case "workspaces":
		rows, err := app.Workspaces(ctx)
		e = err
		if e == nil {
			message = &v1.ListAccessibleWorkspacesResponse{Workspaces: rows}
		}
	case "projects":
		rows, err := app.Projects(ctx, *workspace)
		e = err
		if e == nil {
			message = &v1.ListProjectsResponse{Projects: rows}
		}
	case "teams":
		rows, err := app.ProjectTeams(ctx, *workspace, *project)
		e = err
		if e == nil {
			message = &v1.ListProjectTeamsResponse{ProjectTeams: rows}
		}
	case "members":
		rows, err := app.Members(ctx, *workspace)
		e = err
		if e == nil {
			message = &v1.ListMembersResponse{Members: rows}
		}
	case "threads":
		v := v1.ThreadVisibility_THREAD_VISIBILITY_PUBLISHED
		rows, err := app.Threads(ctx, *workspace, v, dormancyFilter)
		e = err
		if e == nil && *format == "text" {
			return writeThreadsText(os.Stdout, rows, time.Now())
		}
		if e == nil {
			message = &v1.ListThreadsResponse{Threads: rows}
		}
	case "messages":
		v := v1.MessageView_MESSAGE_VIEW_PUBLISHED
		message, e = app.Messages(ctx, *workspace, *thread, v)
	case "catch-up":
		return showCatchUp(ctx, os.Stdout, app, catchUpRequest, *jsonOutput)
	case "ancestry":
		result, e = app.Ancestry(ctx, *workspace, *thread)
	case "branches":
		message, e = app.Branches(ctx, *workspace, *thread)
	case "references":
		page, err := app.References(ctx, *workspace, *thread, toolclient.ReferencesOptions{
			Direction: *direction,
			Limit:     int32(*limit),
			Cursor:    *cursor,
		})
		e = err
		if e == nil {
			if *format == "text" && !*jsonOutput {
				return writeReferencesText(os.Stdout, page)
			}
			raw, err := toolclient.MarshalReferencesJSON(page)
			if err != nil {
				return errors.New("response encoding failed")
			}
			_, e = fmt.Fprintln(os.Stdout, string(raw))
			return e
		}
	case "thread":
		var t *v1.Thread
		t, e = app.Thread(ctx, *workspace, *thread)
		if e == nil && t.State == v1.ThreadState_THREAD_STATE_CLOSED {
			fmt.Fprintln(os.Stderr, terminalText("Closed threads accept no replies until a person reopens the thread in the Syntra web app.", "Los hilos cerrados admiten respuestas cuando alguien los reabre en la aplicación web de Syntra."))
		}
		message = t
	case "resolve":
		result, e = app.Resolve(ctx, toolclient.Selection{Workspace: *workspace, Project: *project, Team: *team, Recipient: *recipient, Recipients: splitRecipients(*recipients), AsTeam: *asTeam})
	case "fork":
		q := &v1.ForkThreadRequest{WorkspaceId: *workspace, SourceThreadId: *thread, AnchorMessageId: *messageID, Title: *title, ExtraMemberIds: members, RequestId: *requestID, Visibility: visibility}
		if *noSource || len(sourceMembers) != 0 {
			q.SourceParticipants = &v1.ForkParticipantSelection{UserIds: sourceMembers}
		}
		message, e = app.Fork(ctx, q)
	case "create-branch":
		var selection *v1.ForkParticipantSelection
		if len(members) != 0 {
			selection = &v1.ForkParticipantSelection{UserIds: members}
		}
		message, e = app.CreateBranch(ctx, *workspace, *thread, *title, *requestID, selection)
	case "add-participant":
		message, e = app.AddParticipant(ctx, *workspace, *thread, members[0], *requestID)
	case "decisions":
		message, e = app.Decisions(ctx, decisionQuery())
	case "record-decision":
		q := &v1.RecordDecisionRequest{WorkspaceId: *workspace, ThreadId: *thread, RequestId: *requestID, SourceMessageId: *messageID,
			ExpectedMessageRevision: *revision, Statement: *statement, Reason: *reason, OutboundApproval: *approval}
		if *replaces != "" {
			q.ReplacedDecisionId = replaces
		}
		message, e = app.RecordDecision(ctx, q)
	case "withdraw-decision":
		message, e = app.WithdrawDecision(ctx, &v1.WithdrawDecisionRequest{WorkspaceId: *workspace, ThreadId: *thread, DecisionId: *decisionID,
			RequestId: *requestID, Reason: *reason, OutboundApproval: *approval})
	case "edit-message":
		body, err := readReplyContext(ctx, *contextFile)
		if err != nil {
			return err
		}
		message, e = app.EditPublishedMessage(ctx, &v1.EditPublishedMessageRequest{
			WorkspaceId: *workspace, ThreadId: *thread, MessageId: *messageID, ExpectedRevision: *revision,
			RequestId: *requestID, ContextMarkdown: string(body),
		})
	case "close-thread":
		message, e = app.CloseThread(ctx, &v1.CloseThreadRequest{
			WorkspaceId: *workspace, ThreadId: *thread, ExpectedRevision: *revision,
			RequestId: *requestID, Kind: v1.ClosureKind_CLOSURE_KIND_VALIDATED, Reason: *reason,
		})
	case "milestones":
		message, e = app.Milestones(ctx, *workspace, *thread)
	case "complete-milestone-step":
		q := &v1.CompleteMilestoneStepFromToolRequest{
			WorkspaceId: *workspace, ThreadId: *thread, MilestoneId: *milestoneID, StepId: *stepID,
			RequestId: *requestID, ExpectedStepRevision: *revision, OutboundApproval: *approval,
		}
		if e = toolclient.ValidateCompleteStepRequest(q); e == nil {
			result, e = app.CompleteMilestoneStep(ctx, q)
		}
	case "reopen-milestone-step":
		q := &v1.ReopenMilestoneStepFromToolRequest{
			WorkspaceId: *workspace, ThreadId: *thread, MilestoneId: *milestoneID, StepId: *stepID,
			RequestId: *requestID, ExpectedMilestoneRevision: *revision, Reason: *reason, OutboundApproval: *approval,
		}
		if e = toolclient.ValidateReopenStepRequest(q); e == nil {
			result, e = app.ReopenMilestoneStep(ctx, q)
		}
	case "retry":
		result, e = app.RetryOutbound(ctx, *request, *approval)
		message, _ = result.(proto.Message)
	default:

		switch q := target.(type) {
		case *v1.SendContentRequest:
			message, e = app.Publish(ctx, q)
		case *v1.PublishMilestoneFromToolRequest:
			result, e = app.PublishMilestone(ctx, q)
		case *v1.GetContentSnapshotRequest:
			var s *toolclient.VerifiedSnapshot
			s, e = app.Snapshot(ctx, q, *base)
			if e == nil {
				result, e = s.Output()
			}
		}
	}
	if e != nil {
		var clarification *toolclient.Clarification
		if errors.As(e, &clarification) {
			json.NewEncoder(os.Stdout).Encode(clarification)
		}
		return e
	}
	if message != nil {
		raw, err := toolclient.MarshalToolResult(message)
		if err != nil {
			return errors.New("response encoding failed")
		}
		if args[0] == "thread" || args[0] == "threads" || args[0] == "messages" {
			var notice string
			raw, notice, err = toolclient.AddResultLinks(*p, message, raw)
			if err != nil {
				return errors.New("response encoding failed")
			}
			if notice != "" {
				fmt.Fprintln(os.Stderr, notice)
			}
			raw, err = toolclient.AddLinkedMessage(message, raw, *messageID)
			if err != nil {
				return errors.New("response encoding failed")
			}
		}
		_, e = fmt.Fprintln(os.Stdout, string(raw))
		return e
	}
	if args[0] == "ancestry" && *messageID != "" {
		raw, err := json.Marshal(result)
		if err == nil {
			raw, err = toolclient.AddLinkedMessage(result, raw, *messageID)
		}
		if err != nil {
			return errors.New("response encoding failed")
		}
		_, e = fmt.Fprintln(os.Stdout, string(raw))
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

// A stalled stdin pipe cannot outlive the operation deadline. The command exits
// after cancellation; no blocked input reader is reused for another operation.
func readContentWithContext(ctx context.Context, r io.Reader, target proto.Message) error {
	return runInputWithContext(ctx, func() error {
		return toolclient.ReadContentInputWithCorrections(r, target, func(s string) { fmt.Fprintln(os.Stderr, "syntra:", s) })
	})
}
func runInputWithContext(ctx context.Context, read func() error) error {
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("request input cancelled or deadline exceeded")
	}
}

// openBoundedInput preserves the existing no-follow and regular-file checks.
func openBoundedInput(path string, max int64, label string) (io.Reader, func(), error) {
	if path == "-" {
		return os.Stdin, func() {}, nil
	}
	file, err := openRequestFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("%s file unavailable", label)
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > max {
		file.Close()
		return nil, nil, fmt.Errorf("%s file must be a bounded regular file", label)
	}
	return file, func() { file.Close() }, nil
}
func readReplyContext(ctx context.Context, path string) ([]byte, error) {
	reader, closeInput, err := openBoundedInput(path, 131072, "context")
	if err != nil {
		return nil, err
	}
	defer closeInput()
	// Regular files cannot block on a producer; stdin may be a stalled pipe and
	// retains the operation deadline via the same cancellation wrapper as JSON.
	var data []byte
	read := func() error {
		var e error
		data, e = io.ReadAll(io.LimitReader(reader, 131073))
		if e != nil || len(data) > 131072 {
			return errors.New("context file exceeds limit or cannot be read")
		}
		return nil
	}
	if path != "-" {
		err = read()
	} else {
		err = runInputWithContext(ctx, read)
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// splitRecipients parses the comma-separated --recipients value; empty items are kept so validation rejects them.
func splitRecipients(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}
