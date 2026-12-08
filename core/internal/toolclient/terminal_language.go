package toolclient

// TerminalLanguage affects only text intended for a person. Shared clients
// use English unless a terminal caller explicitly supplies another language.
type TerminalLanguage uint8

const (
	TerminalEnglish TerminalLanguage = iota
	TerminalSpanish
)

func (l TerminalLanguage) Text(english, spanish string) string {
	if l == TerminalSpanish {
		return spanish
	}
	return english
}
