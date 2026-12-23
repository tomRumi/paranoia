package evidence

import (
	"strings"
	"unicode/utf8"
)

// CappedLine ends a branch_diff record that holds only the start of the change (ops/git/gitsync.sh diff): such a record read whole is still a part of the change.
const CappedLine = "[cut: this record holds the first 200000 bytes of the change; the branch holds all of it]"

// parts splits a record into pieces of at most ChangeCut bytes that join to it exactly: each ends at a line end, or at a character when one line is longer than a piece.
func parts(body string) []string {
	var out []string
	for len(body) > ChangeCut {
		n := strings.LastIndexByte(body[:ChangeCut], '\n') + 1
		if n == 0 {
			for n = ChangeCut; n > 1 && !utf8.RuneStart(body[n]); n-- {
			}
		}
		out, body = append(out, body[:n]), body[n:]
	}
	return append(out, body)
}
