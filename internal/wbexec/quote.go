package wbexec

import (
	"strings"
)

// QuoteShellWord returns value as one word for sh and zsh, unchanged when it
// has no character that a shell reads. zsh also reads ^ (EXTENDED_GLOB) and a
// leading = (EQUALS).
func QuoteShellWord(value string) string {
	if value != "" && value[0] != '=' && !strings.ContainsAny(value, " \t\n\"'\\$`*?[]{}();&|<>#~!^") {
		return value
	}
	return SingleQuote(value)
}

// SingleQuote returns value as one single-quoted shell word, whatever it holds.
func SingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
