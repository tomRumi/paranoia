package wfbind

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/graph"
)

// The binding findings of the engine (one per node and slot, with node ids) become the few plain gaps an owner can act on, each with the page that fixes it.
func TestTheBindingFindingsBecomePlainGapsWithLinks(t *testing.T) {
	f := []graph.Finding{
		{Node: "n3", Text: `jr1: n3: the project has not filled the server slot "dashboard"`},
		{Node: "n8", Text: `jr1: n8: the project has not filled the server slot "dashboard"`},
		{Node: "n8", Text: `jr1: n8: the project has not filled the server slot "playwright"`},
		{Text: "jr1: the project has no environment with a recorded image digest"},
		{Text: "jr1: the workflow takes restore points or publishes, and the project has no connector"},
		{Text: `jr1: the project's connector does not offer "mr_open"`},
	}
	gaps := GapsOf("jr1", f)
	if len(gaps) != 3 {
		t.Fatalf("%d gaps, want 3 (tool servers, image, code host or connector): %+v", len(gaps), gaps)
	}
	want := map[string]string{"tool server": "/projects/jr1/container#env-slots", "image": "/projects/jr1/environment/image", "code host or connector": "/projects/jr1/settings"}
	for _, g := range gaps {
		var ok bool
		for k, href := range want {
			if strings.Contains(g.Text, k) && g.Href == href {
				ok = true
			}
		}
		if !ok {
			t.Errorf("a gap that is not one of the plain ones: %+v", g)
		}
		for _, bad := range []string{"n3", "n8", "slot", "jr1:", "digest", "project-jr1"} {
			if strings.Contains(g.Text, bad) {
				t.Errorf("the gap shows %q: %q", bad, g.Text)
			}
		}
	}
	if !strings.Contains(gaps[0].Text, "dashboard") || !strings.Contains(gaps[0].Text, "playwright") {
		t.Errorf("the tool servers are not named once each: %q", gaps[0].Text)
	}
	if got := GapsOf("jr1", []graph.Finding{{Text: "jr1: something new the engine says"}}); len(got) != 1 || got[0].Href != "/projects/jr1/workflow" || strings.Contains(got[0].Text, "jr1:") {
		t.Errorf("a finding that is no known class: %+v", got)
	}
	if len(GapsOf("jr1", nil)) != 0 {
		t.Error("no finding, no gap")
	}
}

// Empty goals are one plain gap with the link to the field: a project without them starts no run.
func TestEmptyGoalsAreAGapLinkedToTheField(t *testing.T) {
	got := GapsOf("jr1", []graph.Finding{{Code: graph.CodeGoals, Text: "jr1: The project has no goals written, so no run starts."}})
	if len(got) != 1 || got[0].Href != "/projects/jr1/settings#goals" || strings.Contains(got[0].Text, "jr1:") {
		t.Errorf("%+v", got)
	}
}

// A missing evidence kind is one plain gap with the link to the field itself, never the generic workflow page.
func TestAMissingEvidenceKindIsAGapLinkedToTheField(t *testing.T) {
	f := []graph.Finding{{Code: graph.CodeEvidenceKind, Text: "jr1: The project declares no evidence kind, so a tester's pass is refused. Choose one under Evidence in the project's settings."}}
	got := GapsOf("jr1", f)
	if len(got) != 1 || got[0].Href != "/projects/jr1/settings#evidence_kind" || strings.Contains(got[0].Text, "jr1:") || !strings.Contains(got[0].Text, "evidence kind") || strings.Contains(got[0].Href, "workflow") {
		t.Errorf("%+v", got)
	}
}

// Only the gap that asks for a tool server is marked as one (a typed field), whatever its link says.
func TestOnlyTheToolServerGapIsMarkedAsOne(t *testing.T) {
	got := GapsOf("jr1", []graph.Finding{{Text: `jr1: n3: the project has not filled the server slot "playwright"`}, {Text: "jr1: the project has no environment with a recorded image digest"}})
	if len(got) != 2 || !got[0].ToolServer || got[1].ToolServer {
		t.Fatalf("%+v", got)
	}
}

// The slot target is answered by the project's targets, so its gap links to the Targets tab, apart from the other tool-server slots (the Container tab).
func TestAGapOfTheTargetSlotLinksToTheTargetsTab(t *testing.T) {
	gaps := GapsOf("jr1", []graph.Finding{{Node: "n8", Text: `jr1: n8: the project has not filled the server slot "target"`}, {Node: "n8", Text: `jr1: n8: the project has not filled the server slot "playwright"`}})
	if len(gaps) != 2 || gaps[0].Href != "/projects/jr1/targets" || !strings.Contains(gaps[0].Text, "targets") || gaps[0].ToolServer || !gaps[1].ToolServer || strings.Contains(gaps[1].Text, "target") {
		t.Fatalf("gaps: %+v", gaps)
	}
}
