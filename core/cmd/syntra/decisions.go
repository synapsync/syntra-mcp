package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"syntra.local/mcp/internal/toolclient"
)

// printDecisionInstructions works offline: it needs no profile and never edits a file.
func printDecisionInstructions(args []string) error {
	f := flag.NewFlagSet("decisions", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	workspace := f.String("workspace", "", "workspace UUID")
	project := f.String("project", "", "project UUID")
	if err := f.Parse(args); err != nil {
		return optionError("decisions", err)
	}
	if f.NArg() != 0 || *workspace == "" || *project == "" {
		return optionError("decisions", nil)
	}
	text, err := toolclient.DecisionInstructions(*workspace, *project)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, terminalText("Paste this block into the AGENTS.md or CLAUDE.md of the repository. Syntra does not edit the file.", "Pega este bloque en el AGENTS.md o CLAUDE.md del repositorio. Syntra no edita el archivo."))
	_, err = fmt.Fprint(os.Stdout, text)
	return err
}
