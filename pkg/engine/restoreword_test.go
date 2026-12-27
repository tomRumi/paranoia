package engine

import (
	"testing"

	"agent_orchestrator/pkg/store/dbtest"
)

// The history line of a code project's restore point names the branch and a short sha, as git does: the full 40 hex is the point's id (data), not words for the owner, and on a
// phone it is one token wider than the card's activity column (journeys run n, /card/JR-1 at 390 px).
func TestARestorePointOfABranchIsShownWithAShortSHA(t *testing.T) {
	dbtest.Parallel(t)
	id := "card/JR-1@2101f754d48800d7ee49d9ffcef8bb2daff07489"
	if got := pointWords(restorePoint{ID: id, Branch: "card/JR-1"}); got != "card/JR-1@2101f754d488" {
		t.Fatalf("shown as %q", got)
	}
	if got := pointWords(restorePoint{ID: "snap-42"}); got != "snap-42" {
		t.Fatalf("a point that is not a branch is shown as its id: %q", got)
	}
}
