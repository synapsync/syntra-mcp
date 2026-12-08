package main

import (
	"os"
	"strings"

	"syntra.local/mcp/internal/toolclient"
)

var machinePresentation bool

// The native CLI has historically used English. Only an explicit language
// selection changes terminal presentation, including in scripts and MCP hosts.
func terminalLanguage() toolclient.TerminalLanguage {
	if machinePresentation {
		return toolclient.TerminalEnglish
	}
	locale := strings.ToLower(strings.TrimSpace(os.Getenv("SYNTRA_LOCALE")))
	if i := strings.IndexAny(locale, "-_.@"); i >= 0 {
		locale = locale[:i]
	}
	if locale == "es" {
		return toolclient.TerminalSpanish
	}
	return toolclient.TerminalEnglish
}

func terminalText(english, spanish string) string {
	return terminalLanguage().Text(english, spanish)
}
