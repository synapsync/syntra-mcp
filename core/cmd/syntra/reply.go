package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
)

type replyOptions struct {
	Account, Workspace, ThreadID, MessageID, ContextMarkdown string
	Uploads                                                  []toolclient.AttachmentDescriptor
}

func reply(ctx context.Context, app *toolclient.App, opts replyOptions) error {
	t, e := app.Thread(ctx, opts.Workspace, opts.ThreadID)
	if e != nil {
		return e
	}
	if e = toolclient.CheckReplyState(t); e != nil {
		return e
	}
	id, e := toolclient.NewRequestID()
	if e != nil {
		return e
	}
	content := &v1.AuthoredContent{FormatVersion: 3, ExpectedAuthorUserId: opts.Account, WorkspaceId: opts.Workspace, ExistingThreadId: &t.Id, Title: t.Title, OriginalDestinationIntent: "everyone in the thread", Destination: &v1.ContentDestination{Target: &v1.ContentDestination_ReplyAll{ReplyAll: true}}, ContextMarkdown: opts.ContextMarkdown}
	if len(opts.Uploads) > 0 {
		if err := toolclient.BindAttachments(content, opts.Uploads); err != nil {
			return err
		}
	}
	if opts.MessageID != "" {
		content.ReplyToMessageId = &opts.MessageID
	}
	if t.ProjectId != "" {
		content.ProjectId = &t.ProjectId
	}
	// Printed first so that an interrupted send can still be retried exactly.
	fmt.Fprintf(os.Stderr, terminalText("Sending reply to every other participant of the thread. Request %s; if the outcome is unknown, run syntra retry --request %s.\n", "Enviando la respuesta a los demás participantes del hilo. Solicitud %s; si el resultado es incierto, ejecuta syntra retry --request %s.\n"), id, id)
	snapshot, e := app.SendReply(ctx, &v1.SendContentRequest{Content: content, RequestId: id, ExpectedThreadRevision: &t.Revision}, t)
	if e != nil {
		return e
	}
	raw, e := toolclient.MarshalToolResult(snapshot)
	if e != nil {
		return errors.New("response encoding failed")
	}
	_, e = fmt.Fprintln(os.Stdout, string(raw))
	return e
}
