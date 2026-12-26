package richtext

import (
	"strings"
	"testing"
	"time"
)

func TestLineIsThePlainWordsOfAText(t *testing.T) {
	for in, want := range map[string]string{
		"Each reply starts a new **run**, but not a new **conversation**.":                         "Each reply starts a new run, but not a new conversation.",
		"# Head\n\n- one\n  - two\n\nsee [the card](/card/PAR-1) and PAR & co\n\n```\nx := 1\n```": "Head one two see the card and PAR & co x := 1",
		"run <name> now\n\n<script>alert(\"a>b\")</script>":                                        "run <name> now <script>alert(\"a>b\")</script>",
		"a \\* b &amp; c <https://x.example/?a=1&b=2> ![alt](u \"t>t\")":                           "a * b & c https://x.example/?a=1&b=2 alt",
		"| a | b |\n|---|---|\n| 1 | 2 |\nline one\nline two":                                      "a b 1 2 line one line two",
		"": "",
	} {
		if got := Line(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Only the start is read: a link or a table row that goes on past a line's length still reads as words, and a text that was cut says so.
func TestLineReadsTheStartAndSaysWhenThereIsMore(t *testing.T) {
	link := "See [the log](https://example.org/" + strings.Repeat("a", 600) + ") now"
	if got := Line(link); got != "See the log now" {
		t.Errorf("a long link address: %q", got)
	}
	if got := Line("**bold** " + strings.Repeat("é", LineMax)); !strings.HasPrefix(got, "bold é") || !strings.HasSuffix(got, "é…") || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("a cut text: %.40q ... %d bytes", got, len(got))
	}
	for _, s := range []string{strings.Repeat("*a ", 20000), strings.Repeat("[", 30000), strings.Repeat("> ", 15000), strings.Repeat("`a``", 7000)} {
		t0 := cpu()
		Line(s)
		if d := cpu() - t0; d > 200*time.Millisecond {
			t.Errorf("dense marks %.12q took %s of processor time", s, d)
		}
	}
}
