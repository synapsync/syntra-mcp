package identity

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeEmail(t *testing.T) {
	valid := map[string]string{
		" \t\r\n\v\fAlice.Tag+Alias@EXAMPLE.COM \t\r\n\v\f": "alice.tag+alias@example.com",
		"a!#$%&'*+-/=?^_`{|}~@sub-domain.example":           "a!#$%&'*+-/=?^_`{|}~@sub-domain.example",
		strings.Repeat("a", 64) + "@example.com":            strings.Repeat("a", 64) + "@example.com",
		"x@" + strings.Repeat("a", 63) + ".com":             "x@" + strings.Repeat("a", 63) + ".com",
	}
	// The complete address ceiling takes precedence over the domain ceiling.
	max := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 57) + ".com"
	if len(max) != 254 {
		t.Fatalf("bad boundary fixture %d", len(max))
	}
	valid[max] = max
	for input, want := range valid {
		t.Run(input, func(t *testing.T) {
			got, err := NormalizeEmail(input)
			if err != nil || got != want {
				t.Fatalf("got %q %v", got, err)
			}
		})
	}
	invalid := []string{"", "a@b", "a@b.c", "a@b.12", "@example.com", "a@@example.com", ".a@example.com", "a.@example.com", "a..b@example.com", "\"a\"@example.com", "a b@example.com", "a\t@example.com", "a\x00@example.com", "a(comment)@example.com", "a@[127.0.0.1]", "ü@example.com", "a@éxample.com", "\u00a0a@example.com", "a@example.com\u00a0", "a@-example.com", "a@example-.com", "a@exam_ple.com", "a@example..com", "a@example.com.", strings.Repeat("a", 65) + "@example.com", "x@" + strings.Repeat("a", 64) + ".com", max + "m"}
	for _, input := range invalid {
		t.Run(input, func(t *testing.T) {
			got, err := NormalizeEmail(input)
			if got != "" || !errors.Is(err, ErrInvalidEmail) {
				t.Fatalf("accepted %q: %q %v", input, got, err)
			}
		})
	}
}
