package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
)

// relativeAge renders how long ago then was, in whole units of the largest fitting
// size. A time in the future (clock skew) reads as just now.
func relativeAge(now, then time.Time) string {
	d := now.Sub(then)
	switch {
	case d < time.Minute:
		return terminalText("just now", "ahora")
	case d < time.Hour:
		return fmt.Sprintf(terminalText("%dm ago", "hace %d min"), int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf(terminalText("%dh ago", "hace %d h"), int(d/time.Hour))
	case d < 14*24*time.Hour:
		return fmt.Sprintf(terminalText("%dd ago", "hace %d d"), int(d/(24*time.Hour)))
	case d < 60*24*time.Hour:
		return fmt.Sprintf(terminalText("%dw ago", "hace %d sem"), int(d/(7*24*time.Hour)))
	case d < 360*24*time.Hour:
		return fmt.Sprintf(terminalText("%dmo ago", "hace %d meses"), int(d/(30*24*time.Hour)))
	default:
		return fmt.Sprintf(terminalText("%dy ago", "hace %d años"), max(1, int(d/(365*24*time.Hour))))
	}
}

// writeThreadsText prints one aligned line per thread. A thread without a
// published message of its own (for example a pending preparation) shows "-".
func writeThreadsText(w io.Writer, threads []*v1.Thread, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, terminalText("AGE\tSTATE\tID\tTITLE", "ANTIGÜEDAD\tESTADO\tID\tTÍTULO"))
	for _, t := range threads {
		age := "-"
		if ts := t.GetLastMessagePublishedAt(); ts != nil && ts.CheckValid() == nil {
			age = relativeAge(now, ts.AsTime())
		}
		state := strings.ToLower(strings.TrimPrefix(t.GetState().String(), "THREAD_STATE_"))
		if t.GetDormant() {
			state = terminalText("dormant", "en reposo")
		} else if terminalLanguage() == toolclient.TerminalSpanish {
			switch state {
			case "open":
				state = "abierto"
			case "closed":
				state = "cerrado"
			case "pending":
				state = "pendiente"
			}
		}
		title := plainLine(t.GetTitle())
		if source := t.GetExternalSource(); source.GetProvider() == "slack" {
			title += " [Syntra · Slack · " + plainLine(source.GetOriginalAuthorName()) + "]"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", age, state, t.GetId(), title)
	}
	return tw.Flush()
}

// plainLine keeps untrusted thread text to one printable line.
func plainLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// writeReferencesText prints a human-readable summary of one references page.
// Untrusted titles and excerpts are flattened to single printable lines.
func writeReferencesText(w io.Writer, page *toolclient.ThreadReferencesPage) error {
	if page == nil {
		return nil
	}
	if len(page.References) == 0 {
		_, err := fmt.Fprintf(w, terminalText("No %s references for thread %s.\n", "No hay referencias %s para el thread %s.\n"), page.Direction, page.ThreadID)
		return err
	}
	for _, ref := range page.References {
		ts := ref.SourcePublishedAt
		if ts == "" {
			ts = "-"
		}
		target := ref.TargetThreadID
		if ref.TargetMessageID != nil && *ref.TargetMessageID != "" {
			target += "/m/" + *ref.TargetMessageID
		}
		if _, err := fmt.Fprintf(w, "[%s] %s  %s (%s/m/%s) -> %s (%s)\n",
			page.Direction, ts, plainLine(ref.SourceThreadTitle), ref.SourceThreadID, ref.SourceMessageID,
			plainLine(ref.TargetThreadTitle), target); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, terminalText("  author: %s\n  source: %s\n  target: %s\n", "  autor: %s\n  origen: %s\n  destino: %s\n"),
			ref.SourceAuthorUserID, ref.SourceURL, ref.URL); err != nil {
			return err
		}
		if ref.SourceBodyExcerpt != "" {
			if _, err := fmt.Fprintf(w, terminalText("  excerpt: %s\n", "  extracto: %s\n"), plainLine(ref.SourceBodyExcerpt)); err != nil {
				return err
			}
		}
	}
	if page.NextPageToken != "" {
		_, err := fmt.Fprintf(w, "next_cursor: %s\n", page.NextPageToken)
		return err
	}
	return nil
}
