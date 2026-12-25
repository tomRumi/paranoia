package broker

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAQuestionsInboxTitleIsPlainWordsCutAtACharacter(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("factory")
	for _, c := range []struct{ name, question, title string }{
		{"marks", "## Which **one**?\n\n- [the log](/runs/1) or `none`", "Which one? the log or none"},
		{"é across byte 120", strings.Repeat("a", 119) + "é and then the rest", strings.Repeat("a", 119) + "…"},
		{"long, with accents", strings.Repeat("é", 200), strings.Repeat("é", 119) + "…"},
	} {
		res, err := callTool(t, cs, "ask_owner", map[string]any{"question": c.question, "why": "w"})
		if err != nil || res.IsError {
			t.Errorf("%s: not asked: %v %q", c.name, err, textOf(res))
			continue
		}
		title := w.q(`(SELECT title FROM ao.inbox_items WHERE run_id=$1 AND body=$2)`, w.runID, c.question)
		if title != c.title || !utf8.ValidString(title) {
			t.Errorf("%s: title %q, want %q", c.name, title, c.title)
		}
	}
}
