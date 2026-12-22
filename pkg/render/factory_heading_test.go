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
	if len(m) != 1 {
		t.Fatalf("the fake harness has %d ready.md heading checks, want 1: %v", len(m), m)
	}
	if !strings.HasPrefix(render.FactoryHeading, m[0][1]) || strings.TrimSpace(m[0][1]) == "" {
		t.Errorf("the fake harness looks for %q at a line start; render writes %q", m[0][1], render.FactoryHeading)
	}
}
