package evidence_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
)

// Brief words the gate's own required entries and nothing else: an optional entry and the product's restore point are not asked of the run, and no entry means no text.
func TestBriefWordsOnlyTheRequiredEntriesARunCanSupply(t *testing.T) {
	gate := &graph.Node{ID: "g", Type: graph.Gate}
	gate.Cfg.Gate = "agent"
	gate.Cfg.Evidence = graph.EvidenceList{
		{Kind: "screenshot", Label: "Shots", Required: true},
		{Kind: "report", Label: "Optional note", Required: false},
		{Kind: "restore_point", Label: "Restore point", Required: true},
		{Kind: "reviewer_check", Label: "Read", Required: true, Check: json.RawMessage(`{"server_not":"notes","class":"read"}`)},
		{Kind: "reviewer_check", Label: "Ran", Required: true, Check: json.RawMessage(`{"artifact_or_step":true}`)},
	}
	gate.Cfg.Consumes = "c"
	// a work step is asked for the files and the like; the reviewer's own entries are the approver's (the gate itself, or the step whose result it consumes)
	got := evidence.Brief([]*graph.Node{gate}, "w", "web")
	for _, want := range []string{"# What the gate asks of you", `- screenshot "Shots": attach_evidence kind screenshot`, "PNG, JPEG or WebP", "[kind:screenshot]"} {
		if !strings.Contains(got, want) {
			t.Errorf("Brief for a work step lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"Optional note", "Restore point", "reviewer_check", "[read-other", "[own-check]"} {
		if strings.Contains(got, not) {
			t.Errorf("Brief for a work step names %q, which it is not asked for:\n%s", not, got)
		}
	}
	for _, node := range []string{"g", "c"} {
		got := evidence.Brief([]*graph.Node{gate}, node, "web")
		for _, want := range []string{"call a read tool of an MCP server other than notes", "[read-other:notes]", "call the factory tool run_check", "[own-check]"} {
			if !strings.Contains(got, want) {
				t.Errorf("Brief for the approver %s lacks %q:\n%s", node, want, got)
			}
		}
		if strings.Contains(got, "screenshot") || strings.Contains(got, "[kind:") {
			t.Errorf("Brief for the approver %s tells it to supply what it judges:\n%s", node, got)
		}
	}
	if evidence.Brief(nil, "w", "") != "" || evidence.Brief([]*graph.Node{{}}, "w", "") != "" {
		t.Error("no gate or no entry must give no text")
	}
}

// The golden file ci/harness-contract reads as the gate section of its fixtures: written from Brief here (go test -run Golden with AO_WRITE_GOLDEN=1), so the contract script has no hand-copied wording.
func TestBriefGoldenForTheHarnessContract(t *testing.T) {
	gate := &graph.Node{ID: "g", Type: graph.Gate}
	gate.Cfg.Gate = "agent"
	gate.Cfg.Consumes = "c"
	gate.Cfg.Evidence = graph.EvidenceList{
		{Kind: "report", Label: "Proposal on the card", Required: true},
		{Kind: "screenshot", Label: "Screenshots", Required: true},
		{Kind: "diff", Label: "Diff", Required: true},
		{Kind: "reviewer_check", Label: "Reviewer read the target system", Required: true, Check: json.RawMessage(`{"server_not":"project_memory","class":"read"}`)},
		{Kind: "reviewer_check", Label: "Reviewer ran the checks itself", Required: true, Check: json.RawMessage(`{"artifact_or_step":true}`)},
	}
	for name, node := range map[string]string{"work": "w", "approver": "c"} {
		got := evidence.Brief([]*graph.Node{gate}, node, "web")
		path := "testdata/gate_" + name + ".golden"
		if os.Getenv("AO_WRITE_GOLDEN") != "" {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil || string(want) != got {
			t.Errorf("%s is not what Brief writes (run with AO_WRITE_GOLDEN=1): %v\n%s", path, err, got)
		}
	}
}

// The own look of a files project is worded by one rule (ownLookFor, lookOf): the gate's page says a command Paranoia ran or a read of a tool server, a web project keeps the workflow's label.
func TestOwnLookLabelFollowsTheProjectKind(t *testing.T) {
	ev := graph.Evidence{Kind: "reviewer_check", Label: "Reviewer read the target", Required: true, Check: json.RawMessage(`{"server_not":"notes","class":"read"}`)}
	if l := evidence.LabelFor(ev, "files"); !strings.Contains(l, "had Paranoia run a check") || evidence.LabelFor(ev, "web") != ev.Label {
		t.Fatalf("%q", l)
	}
	art := graph.Evidence{Kind: "reviewer_check", Label: "x", Check: json.RawMessage(`{"artifact_or_step":true}`)}
	if l := evidence.LabelFor(art, "files"); !strings.Contains(l, "had Paranoia run a check (run_check)") {
		t.Fatalf("%q", l)
	}
}
