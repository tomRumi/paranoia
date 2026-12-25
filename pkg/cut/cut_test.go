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

func TestASummaryOfMaxAccentedCharactersIsKept(t *testing.T) {
	if s := strings.Repeat("é", cut.Max); cut.Keep(s) != s {
		t.Error("a summary of the allowed length lost its end")
	}
}

func TestAtNeverSplitsACharacter(t *testing.T) {
	s := "aé€𐍈z"
	for n := range len(s) + 1 {
		if got := cut.At(s, n); !utf8.ValidString(got) || len(got) > n || !strings.HasPrefix(s, got) {
			t.Errorf("At(%d) = %q", n, got)
		}
	}
}

func TestWhatIsKeptIsAlwaysTextTheDatabaseTakes(t *testing.T) {
	if got := cut.Keep("a\xc3"); got != "a" {
		t.Errorf("half a character was kept: %q", got)
	}
	if got := cut.Short("aé", 2); got != "a... (cut; the rest is not kept)" || cut.Short("aé", 3) != "aé" {
		t.Errorf("Short: %q", got)
	}
}
