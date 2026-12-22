package graph

import (
	"reflect"
	"testing"
)

// GatesFrom is what an approval no longer covers once work is sent back to a node: the gates on the way to the end, a counted edge not followed.
func TestGatesFromListsTheGatesOnTheWayAndNotThoseBehindABackEdge(t *testing.T) {
	g := parse(t, "software.json")
	for _, c := range []struct {
		from string
		want []string
	}{
		{"n2", []string{"n11", "n15", "n4", "n7"}}, // Refinement: every gate of the flow
		{"n5", []string{"n11", "n15", "n7"}},       // Build: not the Refinement gate
		{"n6", []string{"n11", "n15", "n7"}},       // a node inside Build
		{"n8", []string{"n11", "n15"}},             // after the proposal gate
		{"n12", []string{"n15"}},                   // QA
		{"n17", nil},                               // Done
	} {
		if got := g.GatesFrom(c.from); !reflect.DeepEqual(got, c.want) {
			t.Errorf("GatesFrom(%s) = %v, want %v", c.from, got, c.want)
		}
	}
}
