package render_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/render"
)

// The fake harness submits a result only when ready.md offers the factory tools, which it finds by the heading render writes: a reword of either side must fail here, not pass silently
// with a fake that never submits (or always does).
func TestTheFakeHarnessFindsTheFactoryToolsByTheHeadingRenderWrites(t *testing.T) {
	src, err := os.ReadFile("../../harness/fake/run")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`grep -q '\^([^']+)' /inbox/ready\.md`).FindAllStringSubmatch(string(src), -1)
	want := []string{render.FactoryHeading, render.DecisionHeading} // the second makes the fake hand in the owner's decision
	if len(m) != len(want) {
		t.Fatalf("the fake harness has %d ready.md heading checks, want %d: %v", len(m), len(want), m)
	}
	for i, w := range want {
		if !strings.HasPrefix(w, m[i][1]) || strings.TrimSpace(m[i][1]) == "" {
			t.Errorf("the fake harness looks for %q at a line start; render writes %q", m[i][1], w)
		}
	}
}
