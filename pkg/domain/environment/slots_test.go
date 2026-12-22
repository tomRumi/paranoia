package environment

import (
	"reflect"
	"strings"
	"testing"
)

// env_versions.slots holds a server id or "none" per slot (migration 0731); anything else is refused in words, never read as an answer, and SlotsJSON writes what ParseSlots reads.
func TestSlotAnswersReadAndWriteAServerOrNone(t *testing.T) {
	got, err := ParseSlots([]byte(`{"target": 1, "browser": "none"}`))
	want := map[string]SlotAnswer{"target": {Server: 1}, "browser": {None: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSlots: %v %+v", err, got)
	}
	if back, err := ParseSlots(SlotsJSON(want)); err != nil || !reflect.DeepEqual(back, want) {
		t.Fatalf("SlotsJSON does not read back: %v %+v", err, back)
	}
	for _, bad := range []string{`{"target": 0}`, `{"target": -3}`, `{"target": "1"}`, `{"target": false}`, `{"target": "None"}`, `[1]`, `{`} {
		if _, err := ParseSlots([]byte(bad)); err == nil {
			t.Errorf("ParseSlots(%s) is an answer", bad)
		}
	}
	if a := Answered([]byte(`{"target": 1, "browser": "none"}`)); !a["target"] || !a["browser"] || len(a) != 2 {
		t.Errorf("binding counts a None answer filled: %v", a)
	}
	if a := Answered([]byte(`{"target": false}`)); len(a) != 0 {
		t.Errorf("what cannot be read answers nothing: %v", a)
	}
}

// A slot answered None (Q1 of M4) is filled to binding and gives the run nothing: no server, no stdio problem, no target.
func TestASlotAnsweredNoneGivesTheRunNothing(t *testing.T) {
	in := Inputs{Mode: "rw", Agent: 8, Node: "n3", Workflow: fixtureWorkflow, Servers: fixtureServers,
		Env: Environment{Slots: map[string]SlotAnswer{"target": {None: true}, "browser": {None: true}}}}
	p := Compose(in)
	if got := toolList(p); got != "project_memory(every run gets it) agent_memory(every run gets it)" || len(p.Targets) != 0 || len(p.Problems) != 0 {
		t.Fatalf("None gives something: %s targets %+v %+v", got, p.Targets, p.Problems)
	}
	// targets are the only source of the slot: a server the environment still names (the answer from before targets) is read as nothing, so removing the last target leaves the run with no
	// target and no target tool, and the slot is a problem to fix on the Targets tab
	in.Env.Slots["target"] = SlotAnswer{Server: 1}
	p = Compose(in)
	if len(p.Targets) != 0 || hasTool(p, 1) || p.Problem(ProblemSlot) == nil || !strings.Contains(p.Problem(ProblemSlot).Text, "Targets tab") {
		t.Fatalf("the environment's old answer is read: %+v %s %+v", p.Targets, toolList(p), p.Problems)
	}
	in.Targets = []Target{{Name: "site", Server: 1, MayChange: false}}
	if p = Compose(in); len(p.Targets) != 1 || p.Targets[0].Access != "ro" || !hasTool(p, 1) {
		t.Fatalf("a read-only target: %+v", p.Targets)
	}
	in.Targets = nil
	if p = Compose(in); len(p.Targets) != 0 || hasTool(p, 1) {
		t.Fatalf("the last target removed leaves a target: %+v", p.Targets)
	}
}

func hasTool(p RunPlan, id int64) bool {
	for _, t := range p.Tools {
		if t.ID == id {
			return true
		}
	}
	return false
}
