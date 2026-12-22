package graph

import (
	"bytes"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Check is Validate with places: the same texts in the same order, and a finding that names a node in front carries that node, so the designer draws it there.
func TestCheckPlacesTheFindingsValidateWrites(t *testing.T) {
	muts := []func(m map[string]any){
		func(m map[string]any) { node(m, "n3")["agent"] = "nobody" },
		func(m map[string]any) { delete(node(m, "n4"), "evidence") },
		func(m map[string]any) { node(m, "n11")["consumes"] = "n6" },
		func(m map[string]any) {
			mv := m["moves"].(map[string]any)
			mv["nobody"] = []any{[]any{"backlog", "nowhere"}}
		},
	}
	for i, f := range muts {
		g := mutate(t, "software-full.json", f)
		v, c := Validate(g, cat), Check(g, cat)
		if len(v) == 0 || !reflect.DeepEqual(v, texts(c)) {
			t.Fatalf("case %d: Validate %v, Check %v", i, v, c)
		}
		for _, x := range c {
			id := strings.FieldsFunc(x.Text, func(r rune) bool { return r == ' ' || r == ':' })[0]
			if g.Node(id) != nil && x.Node != id {
				t.Errorf("case %d: %q is about %s but is placed on %q", i, x.Text, id, x.Node)
			}
			if strings.HasPrefix(x.Text, "moves:") && x.Role == "" {
				t.Errorf("case %d: a moves finding without its role: %q", i, x.Text)
			}
		}
	}
}

// F9 (engine review): a card placed from the Backlog starts at the entry of its stage, so a move Backlog > QA passes no Build gate. Only the owner may hold such a move.
func TestAMoveTableThatLetsARoleSkipAGateIsAFinding(t *testing.T) {
	g := mutate(t, "software-full.json", func(m map[string]any) {
		mv := m["moves"].(map[string]any)
		mv["deputy-owner"] = append(mv["deputy-owner"].([]any), []any{"backlog", "qa"})
	})
	var hit []Finding
	for _, f := range Check(g, cat) {
		if f.Role == "deputy-owner" && f.From == "backlog" && f.To == "qa" {
			hit = append(hit, f)
		}
	}
	if len(hit) == 0 {
		t.Fatalf("deputy-owner may place into QA past the Build gates, not caught: %v", Validate(g, cat))
	}
	for _, f := range hit {
		if n := g.Node(f.Node); n == nil || n.Type != Gate || !strings.Contains(f.Text, "only the owner may skip a gate") {
			t.Errorf("the finding names the gate it skips: %+v", f)
		}
	}
	// the owner holds Backlog > QA in every seed: allowed (the control of TestValidateCatches is the clean graph)
	if !g.CanMove("owner", "backlog", "qa") {
		t.Fatal("seed changed: the owner no longer places into QA")
	}
}

// F9 beyond the Backlog: the engine asks a stage's gates when a card moves out of that stage, so a hand move from Refinement to QA passes the Refinement gate but never
// the Build gates in between. Any non-owner move forward is a finding for each gate it jumps; a move back, or one that only leaves its own stage, is not. Every seed is clean.
func TestAForwardMoveThatJumpsAStagesGatesIsAFinding(t *testing.T) {
	g := mutate(t, "software-full.json", func(m map[string]any) {
		mv := m["moves"].(map[string]any)
		mv["architect"] = append(mv["architect"].([]any), []any{"refinement", "qa"})
	})
	got := map[string]bool{}
	for _, f := range Check(g, cat) {
		if f.Role == "architect" && f.From == "refinement" && f.To == "qa" && strings.Contains(f.Text, "only the owner may skip a gate") {
			got[f.Node] = true
		}
	}
	// Refinement's own gate n4 is asked on the way out; Build's n7 and n11 are jumped; QA's n15 is still ahead
	if !got["n7"] || !got["n11"] || got["n4"] || got["n15"] {
		t.Fatalf("architect refinement>qa: the jumped gates are n7 and n11 only, got %v (%v)", got, Validate(g, cat))
	}
	files, _ := filepath.Glob(filepath.Join("..", "..", "seed", "graphs", "*.json"))
	for _, f := range files {
		if v := Validate(parse(t, filepath.Base(f)), cat); len(v) > 0 {
			t.Errorf("%s: a seed graph breaks the rules: %v", filepath.Base(f), v)
		}
	}
}

// A graph the designer loads and saves with no edit comes back the same: the canonical form (MarshalIndent of the parsed graph) is a fixed point, and the parsed graph
// validates and lays out the same (an empty list and no list are one: omitempty). Every seed graph, every edge kind (loop, decision, route, policy, condition values).
func TestEverySeedGraphRoundTripsThroughItsCanonicalForm(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "seed", "graphs", "*.json"))
	for _, f := range files {
		g := parse(t, filepath.Base(f))
		c1, err := g.MarshalIndent()
		if err != nil {
			t.Fatal(err)
		}
		g2, err := Parse(c1)
		if err != nil {
			t.Fatalf("%s: the canonical form does not parse: %v", f, err)
		}
		c2, _ := g2.MarshalIndent()
		if !bytes.Equal(c1, c2) {
			t.Errorf("%s: canonical form is not stable", f)
		}
		if fmt.Sprint(g.Stages()) != fmt.Sprint(g2.Stages()) || !reflect.DeepEqual(Validate(g, cat), Validate(g2, cat)) || !reflect.DeepEqual(g.Moves, g2.Moves) || len(g.Edges) != len(g2.Edges) {
			t.Errorf("%s: the parsed graph changed through the canonical form", f)
		}
		for i, e := range g.Edges {
			e2 := g2.Edges[i]
			if e.From != e2.From || e.To != e2.To || e.Kind != e2.Kind || e.Loop != e2.Loop || e.Decision != e2.Decision || (len(e.Route) == 0) != (len(e2.Route) == 0) {
				t.Errorf("%s: edge %d changed: %+v -> %+v", f, i, e, e2)
			}
		}
	}
}

// F9 agrees with the engine on Done: a move to Done needs every gate on the way (engine firstUnpassedGate), so a non-owner build>done skips nothing and is no finding,
// while a jump to a work stage (refinement>qa) still is: the engine asks only the exit gates of the stage it leaves.
func TestAMoveToDoneIsNoSkipButAJumpToAWorkStageIs(t *testing.T) {
	g := mutate(t, "software-full.json", func(m map[string]any) {
		mv := m["moves"].(map[string]any)
		mv["reviewer"] = append(mv["reviewer"].([]any), []any{"build", "done"})
		mv["architect"] = append(mv["architect"].([]any), []any{"refinement", "qa"})
	})
	var done, jump int
	for _, f := range Check(g, cat) {
		if f.Role == "reviewer" && f.To == "done" {
			done++
		}
		if f.Role == "architect" && f.From == "refinement" && f.To == "qa" {
			jump++
		}
	}
	if done != 0 || jump == 0 {
		t.Fatalf("build>done must be clean (the engine asks every gate on the way), refinement>qa a finding: done %d, jump %d: %v", done, jump, Validate(g, cat))
	}
}

// m1 restore drill (2026-11-18): a production project's workflow, saved before scope and live_fact left the kinds, made its export unimportable. A retired kind is a finding a
// stored version may carry (SplitRetired leaves it out; a save in the designer still gets it); a kind that never existed is not.
func TestARetiredEvidenceKindIsAFindingAStoredVersionMayCarry(t *testing.T) {
	for kind, want := range map[string]bool{"live_fact": true, "scope": true, "nonsense": false} {
		g := mutate(t, "software-full.json", func(m map[string]any) {
			node(m, "n4")["evidence"].([]any)[0].(map[string]any)["kind"] = kind
		})
		all := Check(g, cat)
		must, retired := SplitRetired(all)
		if len(all) != 1 {
			t.Fatalf("%s: Check gives %v, want one finding", kind, all)
		}
		if want && (len(must) != 0 || len(retired) != 1 || !strings.Contains(retired[0].Text, "retired")) {
			t.Errorf("%s: a retired kind: must %v, retired %v", kind, must, retired)
		}
		if !want && (len(must) != 1 || len(retired) != 0) {
			t.Errorf("%s: an unknown kind must stay a finding a stored version may not carry: must %v, retired %v", kind, must, retired)
		}
		if v := Validate(g, cat); len(v) != 1 {
			t.Errorf("%s: the designer's save (Validate) must still refuse it: %v", kind, v)
		}
	}
}
