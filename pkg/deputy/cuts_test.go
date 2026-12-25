package deputy

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The cut texts are stored, and Postgres refuses half a character (PAR-190).
func TestTheCutsNeverSplitACharacter(t *testing.T) {
	long := "a" + strings.Repeat("é", 700) // every cut at an even byte falls inside a character
	for name, got := range map[string]string{"truncate": truncate(long, 300), "Line": Proposal{Name: "x", Args: []byte(long)}.Line()} {
		if !utf8.ValidString(got) || !strings.HasSuffix(got, "é...") {
			t.Errorf("%s: %q", name, got[len(got)-10:])
		}
	}
}
