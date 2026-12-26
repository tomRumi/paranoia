package integrations

import "testing"

// A harness whose manifest lists no sign-in kind pairs with every provider, as the save rule and readiness have it.
func TestPairsWithAHarnessThatListsNoKind(t *testing.T) {
	got := PairsWith([]Harness{{Name: "any"}, {Name: "other", Auth: []AuthKind{"anthropic_key"}}}, "none")
	if len(got) != 1 || got[0].Harness != "any" {
		t.Fatalf("pairs = %+v, want the harness that lists no kind", got)
	}
}
