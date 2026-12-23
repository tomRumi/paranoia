package cut_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"agent_orchestrator/pkg/cut"
)

func TestKeep(t *testing.T) {
	if s := strings.Repeat("a", cut.Max); cut.Keep(s) != s {
		t.Error("a text that fits was changed")
	}
	got := cut.Keep("a" + strings.Repeat("é", cut.Max))
	if !strings.HasSuffix(got, "(cut; the rest is not kept)") || !utf8.ValidString(got) {
		t.Errorf("a longer text is cut with no mark, or inside a character: %q", got[len(got)-60:])
	}
}
