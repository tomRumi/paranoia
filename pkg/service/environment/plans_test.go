package environment_test

import (
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
)

// The plan page has one plan per step of the workflow, each what Compose gives a run of that step now (the would-be key), with its problems first as fixes that name the field
// and link to it: an unanswered slot to the slots, a stdio server the image does not carry to the Image page, a step whose agent is missing to the workflow.
func TestPlansAreOnePerStepWithTheirProblemsAsFixes(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Slots = map[string]string{} // playwright (n8's) is left unanswered
	in.Files = []environment.FileUse{{Secret: f.ownFile.ID, File: "admin-password", InRO: true}}
	in.Skills = []string{"greet"}
	v, err := f.save(in)
	if err != nil {
		t.Fatal(err)
	}
	f.st.PutAgentRole(environment.AgentRole{Name: "engineer", Harness: "claude", HarnessVersion: "2.1", Proven: true, Provider: "fake-provider", Model: "m"})
	plans, err := f.s.Plans(bg, "demo")
	if err != nil || len(plans) != 2 || plans[0].Node.ID != "n3" || plans[1].Node.ID != "n8" {
		t.Fatalf("one plan per step, in graph order: %v %+v", err, plans)
	}
	n3, n8 := plans[0], plans[1]
	if n3.Plan.Mode != "ro" || n3.Plan.EnvVersion != v || n3.Plan.Harness != "fake 1" || len(n3.Fixes) != 0 {
		t.Fatalf("n3: %+v", n3)
	}
	if want := []environment.SkillUse{{Name: "review", Why: environment.WhyRole}, {Name: "greet", Why: environment.WhyProject}}; !reflect.DeepEqual(n3.Plan.Skills, want) {
		t.Fatalf("n3's skills: %+v", n3.Plan.Skills)
	}
	if len(n3.Plan.Tools) == 0 || n3.Plan.Tools[0].Name != "site" || len(n3.Plan.Files) != 1 || n3.Plan.Files[0].Credential != "admin-password" {
		t.Fatalf("n3's tools and credentials: %+v %+v", n3.Plan.Tools, n3.Plan.Files)
	}
	if len(n8.Fixes) != 1 || n8.Fixes[0].Href != "/projects/demo/container#env-slots" || !strings.Contains(n8.Fixes[0].Field, "playwright") || !strings.HasSuffix(n8.Fixes[0].Text, ".") {
		t.Fatalf("n8's unanswered slot: %+v", n8.Fixes)
	}

	in = f.input()
	in.Slots = map[string]string{"playwright": "browser"} // the image carries no browser
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Agent: "architect", Mode: "ro", Slots: []string{"target"}}, {ID: "n9", Agent: "ghost", Mode: "ro"}, {ID: "n4", Name: "Owner OK"}}) // n4: an owner gate, no agent, no run
	plans, err = f.s.Plans(bg, "demo")
	if err != nil || len(plans) != 2 { // the owner gate has no plan
		t.Fatal(err, plans)
	}
	if fx := plans[0].Fixes; len(fx) != 0 {
		t.Fatalf("a slot no step asks for any more is no problem: %+v", fx)
	}
	if g := plans[1]; g.Error == "" || len(g.Fixes) != 1 || g.Fixes[0].Href != "/projects/demo/workflow" || strings.Contains(g.Error+g.Fixes[0].Text, "ghost") {
		t.Fatalf("a step whose agent is missing: %+v", g)
	}
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n8", Agent: "engineer", Mode: "rw", Slots: []string{"target", "playwright"}}})
	plans, _ = f.s.Plans(bg, "demo")
	if fx := plans[0].Fixes; len(fx) != 1 || fx[0].Href != "/projects/demo/environment/image" || !strings.Contains(fx[0].Text, "browser") {
		t.Fatalf("a stdio server the image does not carry: %+v", fx)
	}
	if _, err := f.s.Plans(bg, "nope"); code(err) != 404 {
		t.Fatalf("a project that is not there: %v", err)
	}
}

// The run page shows the plan the grant recorded, with its fixes; a run started before plans were recorded is said to be one, with its environment version, never shown as a
// run that got no tools.
func TestTheRunPageReadsTheRecordedPlanOrSaysThereIsNone(t *testing.T) {
	f := newFixture(t)
	p := environment.RunPlan{Mode: "rw", EnvVersion: 4, Tools: []environment.ToolUse{{Name: "site", Kind: "http", Why: environment.WhyEnv}},
		Problems: []environment.Finding{{Code: environment.ProblemSlot, Name: "playwright", Text: "the step n8 asks for the slot playwright"}}}
	f.st.PutRecorded(41, environment.Recorded{Plan: &p, EnvVersion: 4, Project: "demo"})
	f.st.PutRecorded(40, environment.Recorded{EnvVersion: 3, Project: "demo"})
	v, err := f.s.RunPlan(bg, 41)
	if err != nil || !v.Recorded || !reflect.DeepEqual(v.Plan, p) || len(v.Fixes) != 1 || v.Fixes[0].Href != "/projects/demo/container#env-slots" {
		t.Fatalf("a recorded plan: %v %+v", err, v)
	}
	v, err = f.s.RunPlan(bg, 40)
	if err != nil || v.Recorded || v.EnvVersion != 3 || len(v.Plan.Tools) != 0 {
		t.Fatalf("a run from before plans: %v %+v", err, v)
	}
	if _, err := f.s.RunPlan(bg, 99); code(err) != 404 {
		t.Fatalf("a run that is not there: %v", err)
	}
}

// The run page shows what the run received beside its plan, and the differences Compare finds (none: "Matches the plan"); a run with nothing received has no comparison.
func TestTheRunPageComparesWhatTheRunReceivedWithItsPlan(t *testing.T) {
	f := newFixture(t)
	p := environment.RunPlan{Mode: "rw", Image: "img@sha256:aa", Tools: []environment.ToolUse{{Name: "site", Kind: "http"}}, Skills: []environment.SkillUse{{Name: "greet"}}}
	l := environment.Launched{Image: "img@sha256:aa", Skills: []string{"greet"}}
	ok := environment.Received{Source: "fake", Skills: []string{"greet"}, Tools: []string{"site", "factory"}, Launcher: l}
	off := environment.Received{Source: "fake", Tools: []string{"site"}, Launcher: l}
	f.st.PutRecorded(51, environment.Recorded{Plan: &p, Received: &ok, Project: "demo"})
	f.st.PutRecorded(52, environment.Recorded{Plan: &p, Received: &off, Project: "demo"})
	f.st.PutRecorded(53, environment.Recorded{Plan: &p, Project: "demo"})
	if v, err := f.s.RunPlan(bg, 51); err != nil || v.Received == nil || len(v.Mismatches) != 0 {
		t.Fatalf("a run that received its plan: %v %+v", err, v)
	}
	if v, err := f.s.RunPlan(bg, 52); err != nil || !reflect.DeepEqual(v.Mismatches, []environment.Mismatch{{What: "skill", Name: "greet", Planned: true}}) {
		t.Fatalf("a skill not received: %v %+v", err, v.Mismatches)
	}
	if v, err := f.s.RunPlan(bg, 53); err != nil || v.Received != nil || v.Mismatches != nil {
		t.Fatalf("nothing received: %v %+v", err, v)
	}
}
