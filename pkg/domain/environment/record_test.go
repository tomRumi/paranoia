package environment

import (
	"reflect"
	"strings"
	"testing"
)

// The plan the grant records reads back as it was composed; a run from before plans were recorded (NULL) has none, which is not an empty plan; a broken record is an error.
func TestARecordedPlanReadsBackAndAMissingOneIsNotAnEmptyPlan(t *testing.T) {
	in := Inputs{Mode: "rw", Node: "n3", Workflow: fixtureWorkflow, Servers: fixtureServers, Harness: "pi 0.9", Role: []string{"review"}, Names: map[int64]string{4: "site-admin"},
		Env: Environment{Number: 7, Image: "localhost/x@sha256:ab", Extra: []int64{9}, Carried: []string{"browser"}, Skills: []string{"team/audit", "review"},
			Slots: map[string]SlotAnswer{"target": {Server: 1}, "browser": {Server: 2}}, Files: []FileUse{{Secret: 4, File: "admin-password", InRO: true}}}}
	p := Compose(in)
	got, ok, err := ReadRecord(Record(p))
	if err != nil || !ok || !reflect.DeepEqual(got, p) {
		t.Fatalf("round trip: %v %v\n got %+v\nwant %+v", ok, err, got, p)
	}
	if p.EnvVersion != 7 || p.Image != "localhost/x@sha256:ab" || p.Harness != "pi 0.9" || p.Files[0].Credential != "site-admin" {
		t.Fatalf("where the run runs and the credential's name: %+v", p)
	}
	if want := []SkillUse{{"review", WhyRole}, {"team/audit", WhyProject}}; !reflect.DeepEqual(p.Skills, want) {
		t.Fatalf("skills: the role's first, each name once: %+v", p.Skills)
	}
	if raw := string(Record(p)); strings.Contains(raw, "value") || !strings.Contains(raw, `"credential":"site-admin"`) {
		t.Fatalf("the record holds names, never a value: %s", raw)
	}
	for _, raw := range []string{"", "null"} {
		if _, ok, err := ReadRecord([]byte(raw)); ok || err != nil {
			t.Errorf("%q: a run with no recorded plan must say so (ok=false), not read as a plan: %v %v", raw, ok, err)
		}
	}
	if _, ok, err := ReadRecord([]byte(`{"tools":7}`)); ok || err == nil {
		t.Errorf("a broken record must be an error: %v %v", ok, err)
	}
}

// A slot the run's node asks for and the environment does not answer is a problem of the plan; an answer of None, a fixed tool and another node's slot are not.
func TestAnUnansweredSlotOfTheRunsNodeIsAProblem(t *testing.T) {
	wf := []NodeSlots{{ID: "n3", Slots: []string{"target", "browser", "project_memory", "spare"}}, {ID: "n6", Slots: []string{"other"}}}
	p := Compose(Inputs{Mode: "ro", Node: "n3", Workflow: wf, Servers: fixtureServers, Env: Environment{Slots: map[string]SlotAnswer{"target": {None: true}, "spare": {None: true}}}})
	if got := p.Names(ProblemSlot); !reflect.DeepEqual(got, []string{"browser"}) {
		t.Fatalf("unanswered: %v (%+v)", got, p.Problems)
	}
	if f := p.Problem(ProblemSlot); !strings.Contains(f.Text, "browser") || strings.Contains(f.Text, "n3") {
		t.Fatalf("the words name the tool server and not the node id: %q", f.Text)
	}
}
