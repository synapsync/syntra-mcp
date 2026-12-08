package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/toolclient"
	"testing"
	"time"
)

func TestHumanLocaleSelection(t *testing.T) {
	for _, tc := range []struct{ locale, want string }{{"", "AGE"}, {"en", "AGE"}, {"es-MX", "ANTIGÜEDAD"}, {"fr", "AGE"}} {
		t.Run(tc.locale, func(t *testing.T) {
			t.Setenv("SYNTRA_LOCALE", tc.locale)
			var out bytes.Buffer
			if err := writeThreadsText(&out, []*v1.Thread{{Title: "Example"}}, time.Now()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("got %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestSpanishReplyKeepsExactCommand(t *testing.T) {
	t.Setenv("SYNTRA_LOCALE", "es")
	var out bytes.Buffer
	if err := writePreparedReply(&out, "message", "request", []byte(`{"value":"x"}`), "/tmp/profile", "reviewed"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Mensaje preparado") || !strings.Contains(out.String(), `syntra publish --file - --base 'request' --profile-dir '/tmp/profile' --approval 'reviewed'`) {
		t.Fatal(out.String())
	}
}

func TestHumanDiagnosticsDoNotChangeMachineErrors(t *testing.T) {
	t.Setenv("SYNTRA_LOCALE", "es")
	err := errors.New("login method must be browser or otp")
	if got := humanDiagnostic(err, []string{"login"}); !strings.Contains(got, "método") {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"mcp"}, {"threads", "--format", "json"}, {"messages"}} {
		if got := humanDiagnostic(err, args); got != err.Error() {
			t.Fatalf("%v: %q", args, got)
		}
	}
	t.Setenv("SYNTRA_LOCALE", "en")
	if got := humanDiagnostic(err, []string{"login"}); got != err.Error() {
		t.Fatal(got)
	}
}

func TestConnectionDiagnosticKeepsSharedErrorInEnglish(t *testing.T) {
	t.Setenv("SYNTRA_LOCALE", "es")
	err := toolclient.ProfileError("/tmp/syntra", os.ErrNotExist)
	original := err.Error()
	if got := humanDiagnostic(err, []string{"status"}); !strings.Contains(got, "No hay conexión") || !strings.Contains(got, "--profile-dir") {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"mcp"}, {"messages"}} {
		if got := humanDiagnostic(err, args); got != original {
			t.Fatalf("%v: %q", args, got)
		}
	}
	if err.Error() != original {
		t.Fatal("shared error changed")
	}
}

func TestCompiledLocaleKeepsJSONErrorsEnglish(t *testing.T) {
	binary := buildCLI(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"threads", "--bogus"}, "invalid or missing option"},
		{[]string{"threads", "--help"}, "Uso:"},
		{[]string{"login", "--method", "invalid"}, "El método"},
	} {
		cmd := exec.Command(binary, tc.args...)
		cmd.Env = append(fixtureEnvironment(), "SYNTRA_LOCALE=es", "XDG_CONFIG_HOME="+t.TempDir())
		out, _ := cmd.CombinedOutput()
		if !strings.Contains(string(out), tc.want) {
			t.Fatalf("%v: %s", tc.args, out)
		}
	}
}
