package tools

import (
	_ "embed"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/redact"
)

// JournalPatterns are the secret shapes read_journal masks besides the values pkg/redact knows: a journal holds secrets of no run (a vault token, a key in an error), so their values are
// unknown and only their shape can be matched. They hold every shape of ci/canary-patterns.txt (TestJournalPatternsCoverTheCanaries), bearer and basic credentials, and key=value pairs.
//
//go:embed journal-patterns.canary
var journalPatterns string

// The shapes are in journal-patterns.canary, one per line: a secret's shape is what ci/gates/canary.sh looks for, and *.canary is the file kind it leaves out on purpose.
var JournalPatterns = func() (out []string) {
	for _, l := range strings.Split(journalPatterns, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return
}()

var journalRes = func() []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range JournalPatterns {
		out = append(out, regexp.MustCompile(p))
	}
	return out
}()

// cutShape is a token of the four shapes a run's own tools hold, shortened by a cut (PAR-238): redact.MinPiece or more characters of it, standing at the start of a word, behind "_", a
// percent-encoded character or a character JSON writes with a backslash. Group 2 is the piece. Accepted: a text that ends in "sk-learn" is masked too.
var cutShape = regexp.MustCompile(`(^|[^A-Za-z0-9]|\\[bfnrt]|\\u[0-9A-Fa-f]{4}|%[0-9A-Fa-f]{2})(gh[pousr]_[A-Za-z0-9]{2,19}|sk-[A-Za-z0-9_-]{3,19}|hvs\.[A-Za-z0-9_-]{2,15}|AKIA[0-9A-Z]{2,15})$`)

// shapeWindow is more than the longest match of cutShape, so "^" never matches at the start of the window.
const shapeWindow = 64

// RedactPatterns masks every JournalPatterns match, and a shortened token at a cut (redact.CutPlaces); a key=value pair keeps its key.
func RedactPatterns(b []byte) []byte {
	var cuts [][2]int
	for _, p := range redact.CutPlaces(b) {
		from := max(0, p-shapeWindow)
		if m := cutShape.FindSubmatchIndex(b[from:p]); m != nil {
			cuts = append(cuts, [2]int{from + m[4], p})
		}
	}
	b = redact.Cover(b, cuts)
	for i, re := range journalRes {
		if i == len(journalRes)-1 {
			b = re.ReplaceAll(b, []byte("${1}${2}"+redact.Mask))
			continue
		}
		b = re.ReplaceAll(b, []byte(redact.Mask))
	}
	return b
}
