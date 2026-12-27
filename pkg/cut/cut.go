// Package cut bounds a harness's, a program's or an error's text before it is stored in a history row or a reason: what is left out is said to be gone, as no inbox file can have it.
package cut

import (
	"strings"
	"unicode/utf8"
)

// Max is how much of such a text is kept: as much as a result's summary (pkg/broker submit_result).
const Max = 4000

// gone says that the rest of a text is not kept anywhere.
const gone = "... (cut; the rest is not kept)"

// Text is s as the database takes it: bytes that are not UTF-8 (a read cut inside a character, a binary page) become U+FFFD and NUL bytes are taken out. A row Postgres refuses is a row
// lost, so text from an agent or a tool goes through this before it is stored.
func Text(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// Keep is s as the database takes it (valid UTF-8), or its first Max characters (what a summary may have) with the mark that the rest is gone.
func Keep(s string) string {
	s = strings.ToValidUTF8(s, "")
	if utf8.RuneCountInString(s) <= Max {
		return s
	}
	return string([]rune(s)[:Max]) + gone
}

// Short is s, or its start in at most n bytes (At) with the mark that the rest is gone.
func Short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return At(s, n) + gone
}

// At is the start of s in at most n bytes, never half a character. The caller says that it cut.
func At(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
