package render

import (
	"strings"
	"testing"
)

// Instructions the owner edited are never re-seeded: the deputy-owner is still told what holds now about moving cards (PAR-121).
func TestEditedInstructionsStillSayHowTheDeputyOwnerMovesCards(t *testing.T) {
	for name, c := range map[string]struct {
		agent, text string
		told        bool
	}{
		"edited, old line":      {"deputy-owner", "Never move a card or decide for the owner.", true},
		"the current seed text": {"deputy-owner", "Moving cards: act with moves_move where the workflow lets you.", false},
		"another agent":         {"engineer", "Build.", false},
	} {
		got := roleText(&run{AgentName: c.agent, AgentMD: c.text})
		if has := strings.Contains(got, movesNote); has != c.told {
			t.Errorf("%s: note given %v, want %v", name, has, c.told)
		}
	}
}
