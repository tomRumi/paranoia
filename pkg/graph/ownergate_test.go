package graph

import "testing"

// Which verdicts of which steps of the software workflow put a result in front of the owner: the duty to hand in a decision is exactly these.
func TestOwnerGateAfter(t *testing.T) {
	g := parse(t, "software.json")
	want := map[string]string{"n3 done": "n4", "n7 escalate": "n7", "n10 escalate": "n11", "n11 escalate": "n11", "n13 pass": "n15"}
	for _, n := range g.Nodes {
		for _, v := range []string{"done", "approve", "pass", "escalate", "bug", "fail", CouldNotFinish} {
			if n.Type != Agent && n.Type != Gate {
				continue
			}
			gate, ok := g.OwnerGateAfter(n.ID, v)
			if w := want[n.ID+" "+v]; w != "" && (!ok || gate != w) {
				t.Errorf("%s %s: gate %q %v, want %s", n.ID, v, gate, ok, w)
			}
		}
	}
	for _, none := range []string{"n3 could_not_finish", "n6 done", "n6 escalate", "n7 approve", "n8 done", "n10 approve", "n13 bug", "n20 pass", "n20 fail"} {
		var id, v string
		for i := range none {
			if none[i] == ' ' {
				id, v = none[:i], none[i+1:]
			}
		}
		if gate, ok := g.OwnerGateAfter(id, v); ok {
			t.Errorf("%s: owes a decision for %s, want none", none, gate)
		}
	}
}
