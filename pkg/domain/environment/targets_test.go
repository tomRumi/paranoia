package environment

import (
	"reflect"
	"testing"
)

// A node that names the slot "target" gets every live target of the project (not the environment's answer of the slot), each at the step's mode narrowed by the target: rw only for an
// rw step on a target the agents may change.
func TestATargetIsGrantedToTheNodeThatNamesTheSlotAtTheNarrowerAccess(t *testing.T) {
	preview := Target{Name: "preview", Server: 1, MayChange: true, Address: "https://preview.example.org/mcp"}
	live := Target{Name: "live", Server: 9, MayChange: false, Address: "https://www.example.org:8443/mcp"}
	in := func(mode, node string, ts ...Target) Inputs {
		return Inputs{Mode: mode, Node: node, Workflow: fixtureWorkflow, Servers: fixtureServers, Targets: ts}
	}
	for _, c := range []struct {
		name string
		in   Inputs
		want []TargetUse
	}{
		{"rw step: rw on a target the agents may change, ro on one they may only read", in("rw", "n3", preview, live),
			[]TargetUse{{ID: 1, Name: "preview", Access: "rw"}, {ID: 9, Name: "live", Access: "ro"}}},
		{"ro step: ro on both", in("ro", "n3", preview, live), []TargetUse{{ID: 1, Name: "preview", Access: "ro"}, {ID: 9, Name: "live", Access: "ro"}}},
		{"a node that does not name the slot gets none", in("rw", "n6", preview), nil},
		{"a run with no node gets none", in("rw", "", preview), nil},
		{"a target whose server is gone gives nothing", in("rw", "n3", Target{Name: "gone", Server: 77, MayChange: true}), nil},
	} {
		p := Compose(c.in)
		if !reflect.DeepEqual(p.Targets, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, p.Targets, c.want)
		}
	}
	p := Compose(in("rw", "n3", preview, live))
	if got, want := toolList(p), "site("+WhyTarget("preview", "n3")+") other_site("+WhyTarget("live", "n3")+") project_memory("+WhyEveryRun+") agent_memory("+WhyEveryRun+")"; got != want {
		t.Errorf("the servers of the targets, in the targets' order:\n got %s\nwant %s", got, want)
	}
	// the environment's own answer of the slot is not read once the project has targets
	p = Compose(Inputs{Mode: "rw", Node: "n3", Workflow: fixtureWorkflow, Servers: fixtureServers, Env: Environment{Slots: map[string]SlotAnswer{"target": {Server: 9}}}, Targets: []Target{preview}})
	if p.Tools[0].ID != 1 || p.Tools[1].ID == 9 {
		t.Errorf("tools: %+v", p.Tools)
	}
}

// The slot is answered by having a target; with none it is unanswered, as before, unless the environment answers it (None, or a server the old way).
func TestTheTargetSlotIsAnsweredByATarget(t *testing.T) {
	has := func(in Inputs) bool { return Compose(in).Problem(ProblemSlot) != nil }
	base := Inputs{Mode: "rw", Node: "n3", Workflow: []NodeSlots{{ID: "n3", Slots: []string{"target"}}}, Servers: fixtureServers}
	if !has(base) {
		t.Error("no target and no answer: the slot is unanswered")
	}
	withTarget := base
	withTarget.Targets = []Target{{Name: "preview", Server: 1, MayChange: true}}
	if has(withTarget) {
		t.Error("a target answers the slot")
	}
	none := base
	none.Env.Slots = map[string]SlotAnswer{"target": {None: true}}
	if has(none) {
		t.Error("None answers the slot")
	}
}

// A target's host is on the run's egress list, with the reason, once, whatever the mode; a host the environment lists is not listed twice, and an IP address or an address that cannot be read is
// left out (the egress list names hosts, never an address, as ParseEgress holds).
func TestATargetsHostIsOnTheRunsEgressWithItsReason(t *testing.T) {
	ts := []Target{{Name: "preview", Server: 1, MayChange: true, Address: "https://Preview.Example.org:8443/mcp"}, {Name: "live", Server: 9, Address: "https://listed.example.org/mcp"},
		{Name: "local", Server: 2, Address: "http://127.0.0.1:8321/mcp"}, {Name: "bad", Server: 3, Address: "::not a url"}}
	in := Inputs{Mode: "ro", Node: "n3", Workflow: fixtureWorkflow, Servers: fixtureServers, Targets: ts, Env: Environment{Egress: []EgressRow{{Host: "listed.example.org", AllowedIn: EgressBoth}}}}
	var got []EgressUse
	for _, e := range Compose(in).Egress {
		if e.Why != WhyEgressEnv {
			got = append(got, e)
		}
	}
	want := []EgressUse{{Host: "preview.example.org", Mode: EgressBoth, Why: WhyTargetHost("preview")}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("egress:\n got %+v\nwant %+v", got, want)
	}
	in.Node = "n6" // a node that does not name the slot reaches no target host
	for _, e := range Compose(in).Egress {
		if e.Why == WhyTargetHost("preview") {
			t.Errorf("a step without the target slot has the host: %+v", e)
		}
	}
}
