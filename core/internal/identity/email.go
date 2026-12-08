// Package identity holds canonical identity values shared by admission paths.
package identity

import (
	"errors"
	"strings"
)

var ErrInvalidEmail = errors.New("invalid email")

// NormalizeEmail applies the frozen ASCII dot-atom/DNS admission grammar. It
// deliberately does not fold aliases or accept quoted, Unicode or literal hosts.
func NormalizeEmail(raw string) (string, error) {
	email := strings.Trim(raw, " \t\r\n\v\f")
	if len(email) > 254 || strings.Count(email, "@") != 1 {
		return "", ErrInvalidEmail
	}
	for i := range len(email) {
		if email[i] > 127 {
			return "", ErrInvalidEmail
		}
	}
	email = strings.ToLower(email) // Input is ASCII, so case folding is ASCII only.
	local, domain, _ := strings.Cut(email, "@")
	if len(local) < 1 || len(local) > 64 || len(domain) > 253 {
		return "", ErrInvalidEmail
	}
	for _, atom := range strings.Split(local, ".") {
		if atom == "" {
			return "", ErrInvalidEmail
		}
		for i := range len(atom) {
			c := atom[i]
			if !letter(c) && !(c >= '0' && c <= '9') && !strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", rune(c)) {
				return "", ErrInvalidEmail
			}
		}
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", ErrInvalidEmail
	}
	for _, label := range labels {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrInvalidEmail
		}
		for i := range len(label) {
			c := label[i]
			if !letter(c) && !(c >= '0' && c <= '9') && c != '-' {
				return "", ErrInvalidEmail
			}
		}
	}
	last := labels[len(labels)-1]
	if len(last) < 2 {
		return "", ErrInvalidEmail
	}
	for i := range len(last) {
		if !letter(last[i]) {
			return "", ErrInvalidEmail
		}
	}
	return email, nil
}
func letter(c byte) bool { return c >= 'a' && c <= 'z' }
