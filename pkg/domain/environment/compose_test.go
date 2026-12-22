package environment

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The servers of a fixture: two the environment can list (site an http target, browser a stdio one), two memories every run gets, one stdio server marked all_runs (never given
// that way), and the deputy's own tools. The agents: 7 the deputy, 8 an engineer.
var fixtureServers = map[int64]Server{
	1: {ID: 1, Name: "site", Kind: KindHTTP},
	2: {ID: 2, Name: "browser", Kind: KindStdio},
	3: {ID: 3, Name: "project_memory", Kind: KindHTTP, AllRuns: true},
	4: {ID: 4, Name: "agent_memory", Kind: KindHTTP, AllRuns: true},
	5: {ID: 5, Name: "stdio_all", Kind: KindStdio, AllRuns: true},
	6: {ID: 6, Name: "deputy_tools", Kind: KindHTTP, Owner: 7},
	9: {ID: 9, Name: "other_site", Kind: KindHTTP},
}

// fixtureWorkflow: n3 (an engineer step) lists the target and browser slots, n6 (the tester's) only the browser, n8 lists the deputy's tools as a slot.
var fixtureWorkflow = []NodeSlots{{ID: "n3", Slots: []string{"target", "browser"}}, {ID: "n6", Slots: []string{"browser"}}, {ID: "n8", Slots: []string{"deputy"}}}

func toolList(p RunPlan) string {
	var out []string
	for _, t := range p.Tools {
		out = append(out, fmt.Sprintf("%s(%s)", t.Name, t.Why))
	}
	return strings.Join(out, " ")
}

// Compose's servers are the rule of pkg/ready ServerIDs moved (M4 §3.1): every case of the old SQL rule and of the broker's grant tests (the slot binding of target_test, the memory
// servers of memory_test and isolation_test, the deputy's own tools of cardless_test, brainstorm) on one table, each with the order the grant hands them out in.
func TestComposeGivesTheServersOfTheOldRuleInItsOrder(t *testing.T) {
	slots := map[string]SlotAnswer{"target": {Server: 1}, "browser": {Server: 2}, "deputy": {Server: 6}}
	mem := "project_memory(" + WhyEveryRun + ") agent_memory(" + WhyEveryRun + ")"
	for _, c := range []struct {
		name string
		in   Inputs
		want string
	}{
		{"no environment list and no node: the memories only", Inputs{Mode: "rw"}, mem},
		{"the environment's list first, in its order", Inputs{Mode: "rw", Env: Environment{Extra: []int64{9, 1}}},
			"other_site(" + WhyEnv + ") site(" + WhyEnv + ") " + mem},
		{"the node's filled slots after the list (stdio servers too)", Inputs{Mode: "rw", Node: "n3", Workflow: fixtureWorkflow, Targets: []Target{{Name: "site", Server: 1, MayChange: true}}, Env: Environment{Extra: []int64{9}, Slots: slots}},
			"other_site(" + WhyEnv + ") site(target site of node n3) browser(slot browser of node n3) " + mem},
		{"only the run's own node's slots", Inputs{Mode: "ro", Node: "n6", Workflow: fixtureWorkflow, Env: Environment{Slots: slots}},
			"browser(slot browser of node n6) " + mem},
		{"a slot the project has not filled, or filled with a server that is gone, gives nothing", Inputs{Mode: "rw", Node: "n3", Workflow: fixtureWorkflow, Env: Environment{Slots: map[string]SlotAnswer{"browser": {Server: 99}}}},
			mem},
		{"no node: no slot", Inputs{Mode: "rw", Workflow: fixtureWorkflow, Env: Environment{Slots: slots}}, mem},
		{"a node with no readable workflow: no slot", Inputs{Mode: "rw", Node: "n3", Env: Environment{Slots: slots}}, mem},
		{"a server both listed and a slot's is given once, as listed", Inputs{Mode: "rw", Node: "n3", Workflow: fixtureWorkflow, Env: Environment{Extra: []int64{1}, Slots: slots}},
			"site(" + WhyEnv + ") browser(slot browser of node n3) " + mem},
		{"an all_runs server listed by the environment is given once, where listed", Inputs{Mode: "rw", Env: Environment{Extra: []int64{4}}},
			"agent_memory(" + WhyEnv + ") project_memory(" + WhyEveryRun + ")"},
		{"a brainstorm run gets no all_runs server", Inputs{Mode: "brainstorm", Env: Environment{Extra: []int64{1}}}, "site(" + WhyEnv + ")"},
		{"an agent's own server is never given through the list or a slot", Inputs{Mode: "rw", Agent: 8, Node: "n8", Workflow: fixtureWorkflow, Env: Environment{Extra: []int64{6}, Slots: slots}}, mem},
		{"nor to its own agent's card run", Inputs{Mode: "rw", Agent: 7, Env: Environment{Extra: []int64{6}}}, mem},
		{"nor to another agent's run with no card", Inputs{Mode: "rw", Agent: 8, CardLess: true}, mem},
		{"its own agent's run with no card gets it, last", Inputs{Mode: "rw", Agent: 7, CardLess: true, Env: Environment{Extra: []int64{6, 1}}},
			"site(" + WhyEnv + ") " + mem + " deputy_tools(" + WhyOwn + ")"},
		{"a brainstorm run of its agent with no card gets it too", Inputs{Mode: "brainstorm", Agent: 7, CardLess: true}, "deputy_tools(" + WhyOwn + ")"},
	} {
		c.in.Servers = fixtureServers
		if got := toolList(Compose(c.in)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// A stdio server is given only when the image carries it (render's stdio list); the plan says which. The environment's danger flag goes with the plan.
func TestThePlanSaysWhichStdioServersTheImageCarries(t *testing.T) {
	in := Inputs{Mode: "rw", Servers: fixtureServers, Env: Environment{Extra: []int64{1, 2}, AllowDangerous: true}}
	if p := Compose(in); p.Tools[1].Name != "browser" || p.Tools[1].Carried || !p.AllowDangerous || strings.Join(p.Given(), " ") != "site project_memory agent_memory" {
		t.Errorf("an image that carries nothing: %+v", p)
	}
	in.Env.Carried = []string{"browser", "site"}
	if p := Compose(in); !p.Tools[1].Carried || p.Tools[0].Carried || strings.Join(p.Given(), " ") != "site browser project_memory agent_memory" {
		t.Errorf("an image that carries the browser (an http server is never 'carried'): %+v", p)
	}
	if !ImageCarries([]byte(`["browser"]`), "browser") || ImageCarries([]byte(`{"browser":1}`), "browser") || ImageCarries(nil, "browser") {
		t.Error("ImageCarries reads the tools list, and only a list")
	}
}

// A step's plan names only what that step asks for: a node without the browser slot has no stdio problem, a node with it does (the image carries nothing), each server once.
func TestAStepsPlanCarriesOnlyItsOwnStdioProblem(t *testing.T) {
	slots := map[string]SlotAnswer{"target": {Server: 1}, "browser": {Server: 2}}
	for _, c := range []struct {
		name string
		in   Inputs
		want []string
	}{
		{"a step that does not ask for the browser", Inputs{Node: "n8", Workflow: fixtureWorkflow, Env: Environment{Slots: slots}}, nil},
		{"a step that asks for it, not carried", Inputs{Node: "n6", Workflow: fixtureWorkflow, Env: Environment{Slots: slots}}, []string{"browser"}},
		{"carried", Inputs{Node: "n6", Workflow: fixtureWorkflow, Env: Environment{Slots: slots, Carried: []string{"browser"}}}, nil},
		{"not filled", Inputs{Node: "n6", Workflow: fixtureWorkflow, Env: Environment{Slots: map[string]SlotAnswer{"target": {Server: 1}}}}, nil},
		{"no workflow", Inputs{Env: Environment{Slots: slots}}, nil},
	} {
		c.in.Servers = fixtureServers
		if got := Compose(c.in).Names(ProblemStdio); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// The project-wide check (the readiness check's, before any run starts) still finds a stdio server that a slot of ANY step names and the image does not carry, each once, whichever
// step is asked about.
func TestTheWorkflowWideStdioCheckFindsAMissingPieceAtAnyStep(t *testing.T) {
	slots := map[string]SlotAnswer{"target": {Server: 1}, "browser": {Server: 2}}
	for _, c := range []struct {
		name string
		in   Inputs
		want int
	}{
		{"asked at a step that does not use it", Inputs{Node: "n8", Workflow: fixtureWorkflow, Env: Environment{Slots: slots}}, 1},
		{"asked with no node", Inputs{Workflow: fixtureWorkflow, Env: Environment{Slots: slots}}, 1},
		{"carried", Inputs{Node: "n8", Workflow: fixtureWorkflow, Env: Environment{Slots: slots, Carried: []string{"browser"}}}, 0},
		{"not filled", Inputs{Workflow: fixtureWorkflow, Env: Environment{Slots: map[string]SlotAnswer{"target": {Server: 1}}}}, 0},
	} {
		c.in.Servers = fixtureServers
		got := WorkflowStdioMissing(c.in)
		if len(got) != c.want || c.want == 1 && (got[0].Name != "browser" || got[0].Code != ProblemStdio || !strings.Contains(got[0].Text, "browser")) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// The plan holds the run's egress list, the one rule: the environment's rows for the run's mode, then the provider's hosts the environment does not list, with the reason.
func TestThePlanHoldsTheEgressListAndWhyEachHostIsThere(t *testing.T) {
	rows := []EgressRow{{Host: "docs.example.org", AllowedIn: "both"}, {Host: "ci.example.org", AllowedIn: "rw"}, {Host: " api.openrouter.ai ", AllowedIn: "ro"}, {Host: "any.example.org"}}
	prov := Provider{Name: "openrouter", Hosts: []string{"API.openrouter.ai.", "models.example.net"}}
	p := Compose(Inputs{Mode: "ro", Env: Environment{Egress: rows}, Provider: prov})
	want := []EgressUse{{"docs.example.org", "both", WhyEgressEnv}, {"api.openrouter.ai", "ro", WhyEgressEnv}, {"any.example.org", "both", WhyEgressEnv},
		{"models.example.net", "both", "added because the agent's provider is openrouter"}}
	if !reflect.DeepEqual(p.Egress, want) {
		t.Fatalf("ro run:\n got %+v\nwant %+v", p.Egress, want)
	}
	if rw := Compose(Inputs{Mode: "rw", Env: Environment{Egress: rows}}); len(rw.Egress) != 3 || rw.Egress[1].Host != "ci.example.org" {
		t.Errorf("rw run: %+v", rw.Egress)
	}
}

// Compose is deterministic: the map of servers is read in id order, so the same inputs always give the same plan.
func TestComposeIsDeterministic(t *testing.T) {
	in := Inputs{Mode: "rw", Agent: 7, CardLess: true, Node: "n3", Workflow: fixtureWorkflow, Servers: fixtureServers,
		Env: Environment{Extra: []int64{9}, Slots: map[string]SlotAnswer{"target": {Server: 1}, "browser": {Server: 2}}}}
	first := Compose(in)
	for i := 0; i < 50; i++ {
		if got := Compose(in); !reflect.DeepEqual(got, first) {
			t.Fatalf("two plans of the same inputs differ:\n%+v\n%+v", got, first)
		}
	}
}

// FixedTools is the one list the workflow check and the canvas read.
func TestFixedToolsAreTheFactoryAndTheTwoMemories(t *testing.T) {
	for _, n := range []string{"factory", "project_memory", "agent_memory"} {
		if !Fixed(n) {
			t.Errorf("%s is not fixed", n)
		}
	}
	if Fixed("target") || Fixed("") || Fixed("factory project_memory") {
		t.Error("a slot name is fixed")
	}
}

// An agent set to no tool servers (slice 10, the researcher) gets none: not the environment's list, not a slot, not the memories every other run has, and no tool credential as a file,
// in ro or rw. What the environment lists for everyone else stays as it was.
func TestAnAgentWithNoToolServersGetsNoServerAndNoCredentialFile(t *testing.T) {
	env := Environment{Extra: []int64{1, 9}, Files: []FileUse{{File: "token", Secret: 5, InRO: true}}}
	for _, mode := range []string{"ro", "rw"} {
		in := Inputs{Mode: mode, CardLess: true, Env: env, Servers: fixtureServers}
		if p := Compose(in); len(p.Tools) == 0 || len(p.Files) == 0 {
			t.Fatalf("%s: the premise: a run gets the environment's servers and files, tools %v files %v", mode, p.Tools, p.Files)
		}
		in.NoToolServers = true
		if p := Compose(in); len(p.Tools) != 0 || len(p.Files) != 0 {
			t.Errorf("%s: an agent with no tool servers got tools %v and files %v", mode, p.Tools, p.Files)
		}
	}
}

// The skill sources whose switch is on are in the plan, by name; the plan's own skill list is still the agent's and the project's.
func TestComposeNamesTheSourcesThatGiveAllTheirSkills(t *testing.T) {
	p := Compose(Inputs{Role: []string{"a"}, Env: Environment{Skills: []string{"b"}}, AllSkills: []string{"local", "team"}})
	if !slices.Equal(p.Sources, []string{"local", "team"}) || len(p.Skills) != 2 {
		t.Fatalf("%+v", p)
	}
	if p := Compose(Inputs{}); p.Sources != nil {
		t.Fatalf("no switch on: %+v", p.Sources)
	}
}
