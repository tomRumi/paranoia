package health

import (
	"strings"
	"testing"
)

// Journey 4 UX note (Card): "kind of proof: none declared" is jargon. The card's Evidence heading says what counts as proof, and a project that chose none says so in plain
// words with where to choose.
func TestTheCardEvidenceSaysInPlainWordsThatNoProofIsChosen(t *testing.T) {
	got := kindWords("")
	for _, bad := range []string{"none declared", "kind of proof"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q still says %q", got, bad)
		}
	}
	if !strings.Contains(got, "Settings") || !strings.Contains(strings.ToLower(got), "not chosen") {
		t.Errorf("it does not say that none is chosen and where to choose: %q", got)
	}
	h := fixtureH(t)
	html, err := h.render("card_evidence", &cardEvidence{Key: "STG-7", Kind: got})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(html); strings.Contains(s, "kind of proof") || !strings.Contains(s, "What counts as proof") {
		t.Errorf("the heading still says kind of proof:\n%s", s)
	}
}
