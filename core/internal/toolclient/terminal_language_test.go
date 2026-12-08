package toolclient

import (
	"bytes"
	"strings"
	"testing"
)

func TestBrowserInstructionsLanguage(t *testing.T) {
	for _, tc := range []struct {
		language TerminalLanguage
		want     string
	}{{TerminalEnglish, "Verification URL:"}, {TerminalSpanish, "URL de verificación:"}} {
		var out bytes.Buffer
		if err := writeBrowserInstructions(&out, "https://example.test/verify", "ABCDEFGH", tc.language); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), "ABCDEFGH") {
			t.Fatal(out.String())
		}
	}
}
