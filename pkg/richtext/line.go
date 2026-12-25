package richtext

import (
	"html"
	"regexp"
	"strings"
)

// LineMax is how many characters of a text Line reads: far more than one line shows, so that a link or a table row that runs past a line's length is still read whole.
const LineMax = 2000

var tags = regexp.MustCompile(`<[^>]*>`)

// Line is the start of a text in plain words on one line, for a list that shows it as text: what HTML shows, without its tags, so the bounds and the rules for links and raw HTML are
// the same. It ends with "…" when the text goes on past LineMax.
func Line(s string) string {
	more := ""
	if r := []rune(s); len(r) > LineMax {
		s, more = string(r[:LineMax]), "…"
	}
	return strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(string(HTML(s)), ""))), " ") + more
}
