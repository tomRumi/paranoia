package evidence

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPartsJoinToTheRecord(t *testing.T) {
	for name, body := range map[string]string{
		"short":                   "diff --git a/x b/x\n+a\n",
		"exactly one part":        strings.Repeat("a", ChangeCut),
		"accents at line ends":    strings.Repeat("+árvíztűrő\n", 5000),
		"a line longer than two":  "x\n" + strings.Repeat("ő€", 10000) + "\nend",
		"a line end on the limit": strings.Repeat("a", ChangeCut-1) + "\n" + strings.Repeat("b", 10),
	} {
		p := parts(body)
		if strings.Join(p, "") != body {
			t.Errorf("%s: the parts do not join to the record", name)
		}
		for i, s := range p {
			if len(s) == 0 || len(s) > ChangeCut || !utf8.ValidString(s) {
				t.Errorf("%s: part %d has %d bytes, whole characters %v", name, i+1, len(s), utf8.ValidString(s))
			}
		}
	}
}

// The script that cuts the record and the reader that must know it was cut share one line.
func TestCappedLineIsTheScriptsLine(t *testing.T) {
	sh, err := os.ReadFile("../../ops/git/gitsync.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sh), CappedLine) || !strings.Contains(string(sh), "head -c 200000") {
		t.Error("ops/git/gitsync.sh no longer ends a capped diff with CappedLine at 200000 bytes")
	}
}
