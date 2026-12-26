package graph

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var cat = Catalog{
	Agents:  map[string]bool{"owner": true, "deputy-owner": true, "architect": true, "engineer": true, "reviewer": true, "tester": true, "itsec": true},
	Servers: map[string]bool{"target": true, "playwright": true, "project_memory": true},
}

func load(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "seed", "graphs", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parse(t *testing.T, name string) *Graph {
	t.Helper()
	g, err := Parse(load(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return g
}

// mutate parses the seed graph, lets f edit its JSON form, and parses the result again.
func mutate(t *testing.T, name string, f func(m map[string]any)) *Graph {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(load(t, name), &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	b, _ := json.Marshal(m)
	g, err := Parse(b)
	if err != nil {
		t.Fatalf("mutated %s: %v", name, err)
	}
	return g
}

func node(m map[string]any, id string) map[string]any {
	for _, n := range m["nodes"].([]any) {
		if nn := n.(map[string]any); nn["id"] == id {
			return nn["cfg"].(map[string]any)
		}
	}
	panic("no node " + id)
}

func TestSeedGraphsAreValid(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "seed", "graphs", "*.json"))
	if len(files) < 5 {
		t.Fatalf("expected the 5 seed graphs, found %d", len(files))
	}
	for _, f := range files {
		g := parse(t, filepath.Base(f))
		if errs := Validate(g, cat); len(errs) > 0 {
			t.Errorf("%s: %v", filepath.Base(f), errs)
		}
	}
}

// every negative case of seeds-v2.py, plus the rw-without-restore-point rule
func TestNegativeCases(t *testing.T) {
	cases := []struct {
		name string
		f    func(m map[string]any)
		want string
	}{
		{"two next edges", func(m map[string]any) {
			m["edges"] = append(m["edges"].([]any), map[string]any{"from": "n15", "to": "n19", "kind": "next"})
		}, "n15 must have exactly one next edge"},
		{"approver has an rw step in the stage (R13)", func(m map[string]any) { node(m, "n7")["approver"] = "engineer" }, "(R13)"},
		{"engineer holds build>qa", func(m map[string]any) {
			mv := m["moves"].(map[string]any)
			mv["engineer"] = append(mv["engineer"].([]any), []any{"build", "qa"})
		}, "only the approver"},
		{"gate with no evidence (R12)", func(m map[string]any) { node(m, "n15")["evidence"] = []any{} }, "must list evidence"},
		{"condition missing a value", func(m map[string]any) {
			var e []any
			for _, x := range m["edges"].([]any) {
				if xm := x.(map[string]any); !(xm["from"] == "n21" && xm["kind"] == "fail") {
					e = append(e, x)
				}
			}
			m["edges"] = e
		}, "n21 has no edge for value \"fail\""},
		{"uncounted cycle", func(m map[string]any) {
			for _, x := range m["edges"].([]any) {
				if xm := x.(map[string]any); xm["kind"] == "bug" {
					delete(xm, "loop")
				}
			}
		}, "has no back or loop edge"},
		{"unknown connector action", func(m map[string]any) { node(m, "n16")["action"] = "other" }, "connector action"},
		{"publish by an agent instead of the connector", func(m map[string]any) {
			for _, n := range m["nodes"].([]any) {
				if nn := n.(map[string]any); nn["id"] == "n16" {
					nn["type"] = "agent"
					nn["cfg"] = map[string]any{"name": "x", "agent": "engineer", "mode": "rw", "mcp": []any{}, "timeout_minutes": 5}
				}
			}
		}, "must lead to a publish connector node"},
		{"publish gate without a required restore point", func(m map[string]any) {
			for _, ev := range node(m, "n15")["evidence"].([]any) {
				if e := ev.(map[string]any); e["kind"] == "restore_point" {
					e["required"] = false
				}
			}
		}, "must require a restore point"},
		{"rw step on the target without restore_point, graph has a connector", func(m map[string]any) { delete(node(m, "n8"), "restore_point") }, "needs restore_point"},
		{"unknown agent", func(m map[string]any) { node(m, "n3")["agent"] = "nobody" }, "does not exist"},
		{"unknown evidence kind", func(m map[string]any) { node(m, "n4")["evidence"].([]any)[0].(map[string]any)["kind"] = "vibes" }, "evidence kind"},
		{"agent gate consuming a node a card can skip", func(m map[string]any) {
			for _, x := range m["edges"].([]any) {
				if xm := x.(map[string]any); xm["from"] == "n22" && xm["to"] == "n10" {
					xm["to"] = "n11" // n22 now leads straight to the gate: n10 can be left out
				}
			}
		}, "can reach the gate without running it"},
		{"agent gate consuming another agent's node", func(m map[string]any) { node(m, "n11")["consumes"] = "n6" }, "another agent"},
		{"owner holds backlog>done (R6-21: the engine places no card in Done)", func(m map[string]any) {
			mv := m["moves"].(map[string]any)
			mv["owner"] = append(mv["owner"].([]any), []any{"backlog", "done"})
		}, "cannot be placed in done from the Backlog"},
	}
	t.Logf("negative cases: %d", len(cases))
	for _, c := range cases {
		g := mutate(t, "software-full.json", c.f)
		errs := Validate(g, cat)
		if len(errs) == 0 {
			t.Errorf("%s: NOT CAUGHT", c.name)
			continue
		}
		if !strings.Contains(strings.Join(errs, "\n"), c.want) {
			t.Errorf("%s: caught, but not as %q: %v", c.name, c.want, errs)
		}
	}
	// control: the unmutated graph is clean, so the cases above are what made it fail
	if errs := Validate(mutate(t, "software-full.json", func(map[string]any) {}), cat); len(errs) != 0 {
		t.Fatalf("control: %v", errs)
	}
}

func TestParseIsStrict(t *testing.T) {
	if _, err := Parse([]byte(`{"schema":1,"implicit":{},"nodes":[],"edges":[],"moves":{},"surprise":1}`)); err == nil {
		t.Error("unknown top-level field accepted")
	}
	if _, err := Parse([]byte(`{"schema":2,"implicit":{},"nodes":[],"edges":[],"moves":{}}`)); err == nil {
		t.Error("schema 2 accepted")
	}
	if _, err := Parse([]byte(`{"schema":1,"implicit":{},"nodes":[{"id":"a","type":"trigger","cfg":{"colour":"red"}}],"edges":[],"moves":{}}`)); err == nil {
		t.Error("unknown cfg field accepted")
	}
	if _, err := Parse([]byte(`{"schema":1,"implicit":{},"nodes":[{"id":"a","type":"trigger","cfg":{}},{"id":"a","type":"stage","cfg":{}}],"edges":[],"moves":{}}`)); err == nil {
		t.Error("duplicate node id accepted")
	}
}

func TestReads(t *testing.T) {
	g := parse(t, "skeleton.json")
	var keys []string
	for _, s := range g.Stages() {
		keys = append(keys, s.Key)
	}
	if got := strings.Join(keys, ","); got != "backlog,build,qa,done,blocked" {
		t.Errorf("stages: %s", got)
	}
	if g.StageOf("n3") != "build" || g.StageOf("n6") != "qa" {
		t.Errorf("stage of agent nodes: %q %q", g.StageOf("n3"), g.StageOf("n6"))
	}
	if !g.CanMove("owner", "backlog", "build") || g.CanMove("owner", "backlog", "done") || g.CanMove("tester", "backlog", "build") {
		t.Error("move matrix")
	}
	if e, ok := g.EdgeOf("n7", "bug"); !ok || !e.Counted() || e.To != "n2" {
		t.Errorf("loop edge: %+v", e)
	}
	if e, _ := g.EdgeOf("n4", Back); !e.Counted() {
		t.Error("back edge not counted")
	}
}

func TestBind(t *testing.T) {
	full := parse(t, "software-full.json")
	srv := map[string]bool{"target": true, "playwright": true}
	good := Project{HasEnv: true, ServerSlots: srv, HasConnector: true, ConnectorVerbs: []string{"restore_point", "verify", "publish", "effect_check", "restore"}}
	if errs := Bind(full, good); len(errs) != 0 {
		t.Fatalf("good project: %v", errs)
	}
	cases := []struct {
		name string
		p    func(p Project) Project
		want string
	}{
		{"no environment", func(p Project) Project { p.HasEnv = false; return p }, "no environment"},
		{"unfilled server slot", func(p Project) Project { p.ServerSlots = map[string]bool{"target": true}; return p }, "server slot"},
		{"no connector", func(p Project) Project { p.HasConnector = false; return p }, "no connector"},
		{"no effect_check", func(p Project) Project { p.ConnectorVerbs = []string{"restore_point", "verify", "publish"}; return p }, "effect_check"},
		{"publish_is_noop without the owner's OK", func(p Project) Project { p.PublishIsNoop = true; return p }, "publish_is_noop"},
	}
	for _, c := range cases {
		errs := Bind(full, c.p(good))
		if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), c.want) {
			t.Errorf("%s: %v", c.name, errs)
		}
	}
	ok := good
	ok.PublishIsNoop, ok.NoopApproved = true, true
	if errs := Bind(full, ok); len(errs) != 0 {
		t.Errorf("publish_is_noop with the owner's OK: %v", errs)
	}
	// a code connector (LLD 4.2) serves the same workflow with its own verbs: the card's branch for the restore point, the merge request, its CI and the merge for the publish
	code := good
	code.ConnectorVerbs = []string{"manifest", "health", "branch_open", "mr_open", "ci_status", "merge"}
	if errs := Bind(full, code); len(errs) != 0 {
		t.Errorf("a code connector: %v", errs)
	}
	code.ConnectorVerbs = []string{"manifest", "branch_open", "merge"}
	if errs := Bind(full, code); len(errs) != 1 || !strings.Contains(errs[0], `"mr_open"`) {
		t.Errorf("a code connector without mr_open: %v", errs)
	}
	// rw agent node on target without restore_point is refused at binding when the project has a connector (it passes Validate when the graph has no connector node)
	g := mutate(t, "recurring-ops.json", func(m map[string]any) { delete(node(m, "n3"), "restore_point") })
	if errs := Validate(g, cat); len(errs) != 0 {
		t.Fatalf("graph without a connector node is valid without restore_point: %v", errs)
	}
	p := Project{HasEnv: true, ServerSlots: map[string]bool{"target": true, "playwright": true}}
	if errs := Bind(g, p); strings.Contains(strings.Join(errs, "\n"), "without restore_point is refused") {
		t.Errorf("a project with no connector must not be refused for the missing restore_point: %v", errs)
	}
	p.HasConnector, p.ConnectorVerbs = true, []string{"restore_point", "verify"}
	if errs := Bind(g, p); len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), "without restore_point is refused") {
		t.Errorf("rw target step without restore_point must be refused at binding: %v", errs)
	}
}

// Binding holds each target to its access (migration 0740): an rw step without restore_point is refused where the project has a connector, naming each target the agents may change; a
// project whose targets they may only read is not refused (the step is never rw there); the slot target is answered by having a target.
func TestBindNamesTheTargetsAnRwStepIsRwOn(t *testing.T) {
	nr := mutate(t, "recurring-ops.json", func(m map[string]any) { delete(node(m, "n3"), "restore_point") })
	ts := func(targets ...BindTarget) Project {
		return Project{HasEnv: true, ServerSlots: map[string]bool{"target": true, "playwright": true}, HasConnector: true, ConnectorVerbs: []string{"restore_point", "verify", "publish", "effect_check", "restore"}, Targets: targets}
	}
	if errs := Bind(parse(t, "recurring-ops.json"), ts(BindTarget{Name: "preview", MayChange: true})); len(errs) != 0 {
		t.Fatalf("a step with restore_point: %v", errs)
	}
	errs := Bind(nr, ts(BindTarget{Name: "preview", MayChange: true}, BindTarget{Name: "live"}))
	if len(errs) != 1 || !strings.Contains(errs[0], "preview") || strings.Contains(errs[0], "live") || !strings.Contains(errs[0], "without restore_point") {
		t.Fatalf("an rw step without restore_point names the target that is rw, not the one only read: %v", errs)
	}
	if errs := Bind(nr, ts(BindTarget{Name: "live"})); len(errs) != 0 {
		t.Fatalf("targets the agents only read: %v", errs)
	}
}

// A node's stage is where the flow gets there going forward, and it may not depend on the order the edges are written in (fresh-eyes: StageOf is a depth-first walk and no
// validation guarantees an order). Here X sits in Build behind a condition whose other branch runs on into QA and a gate that sends work back to X: a walk that followed the back
// edge would give X the stage of the gate when the QA branch happens to be listed first.
func TestAStagesNodesDoNotDependOnTheOrderOfTheEdges(t *testing.T) {
	type e struct{ from, to, kind string }
	edges := []e{{"t", "s1", "next"}, {"s1", "c", "next"}, {"c", "q", "pass"}, {"c", "x", "alt"}, {"x", "q", "next"}, {"q", "g", "next"}, {"g", "d", "next"}, {"g", "x", "back"}}
	build := func(es []e) *Graph {
		var js []string
		for _, x := range es {
			js = append(js, fmt.Sprintf(`{"from":%q,"to":%q,"kind":%q}`, x.from, x.to, x.kind))
		}
		raw := `{"schema":1,"implicit":{"backlog":{"key":"backlog","name":"Backlog"},"blocked":{"key":"blocked","name":"Blocked"}},"nodes":[
			{"id":"t","type":"trigger","cfg":{}},{"id":"s1","type":"stage","cfg":{"key":"build","name":"Build","kind":"work"}},{"id":"c","type":"condition","cfg":{"on":"r","values":["pass","alt"]}},
			{"id":"x","type":"agent","cfg":{"name":"X"}},{"id":"q","type":"stage","cfg":{"key":"qa","name":"QA","kind":"work"}},{"id":"g","type":"gate","cfg":{"gate":"owner"}},
			{"id":"d","type":"stage","cfg":{"key":"done","name":"Done","kind":"done"}}],"edges":[` + strings.Join(js, ",") + `],"moves":{}}`
		g, err := Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 300; i++ {
		es := append([]e(nil), edges...)
		r.Shuffle(len(es), func(a, b int) { es[a], es[b] = es[b], es[a] })
		g := build(es)
		for n, want := range map[string]string{"x": "build", "c": "build", "q": "qa", "g": "qa", "d": "done"} {
			if got := g.StageOf(n); got != want {
				t.Fatalf("edge order %v: node %s is in stage %q, want %q", es, n, got, want)
			}
		}
	}
}

// A condition that reads a verdict after an agent node is the vocabulary that agent is told and held to (VerdictsAfter, the broker, ready.md): its words must be words a run can submit.
func TestVerdictConditionsAfterAnAgentHaveWordsARunCanSubmit(t *testing.T) {
	setValues := func(vals ...any) func(m map[string]any) {
		return func(m map[string]any) { node(m, "n21")["values"] = vals }
	}
	cases := []struct {
		name string
		f    func(m map[string]any)
		want string
	}{
		{"the reserved word", setValues("pass", "could_not_finish"), "reserved"},
		{"an empty word", setValues("pass", ""), "empty"},
		{"a word with spaces around it", setValues("pass", " fail"), "spaces"},
	}
	for _, c := range cases {
		g := mutate(t, "software.json", c.f)
		errs := strings.Join(Validate(g, cat), "\n")
		if !strings.Contains(errs, c.want) || !strings.Contains(errs, "n21") {
			t.Errorf("%s: NOT CAUGHT as %q at n21: %q", c.name, c.want, errs)
		}
	}
}

func TestVerdictsAfterIsWhatTheGraphAcceptsAtAStep(t *testing.T) {
	g := parse(t, "software.json")
	for id, want := range map[string]string{
		"n20": "pass,fail", // the Live check: the next node reads the verdict, and its values are the vocabulary
		"n13": "pass,bug",
		"n8":  "",                           // leads to another agent: no condition, the role's own rules apply
		"n10": "approve,send_back,escalate", // a gate reads it
		"n3":  "",
	} {
		if got := strings.Join(g.VerdictsAfter(id), ","); got != want {
			t.Errorf("VerdictsAfter(%s) = %q, want %q", id, got, want)
		}
	}
	if g.VerdictsAfter("nope") != nil {
		t.Error("an unknown node has no verdicts")
	}
}

// The environment belongs to the project, not to a node (design fn-projenv 3): a graph with no env on any node is valid and binds to a project that has an env;
// an old version that still names env parses, the name is ignored, and writing the graph back drops it. A project with no env cannot bind.
func TestEnvBelongsToTheProjectNotTheNode(t *testing.T) {
	strip := func(m map[string]any) {
		for _, n := range m["nodes"].([]any) {
			delete(n.(map[string]any)["cfg"].(map[string]any), "env")
		}
	}
	for _, name := range []string{"software-full.json", "recurring-ops.json"} {
		g := mutate(t, name, strip)
		if errs := Validate(g, cat); len(errs) != 0 {
			t.Errorf("%s without env: %v", name, errs)
		}
	}
	old := mutate(t, "software-full.json", func(m map[string]any) { node(m, "n3")["env"] = "nowhere" })
	if errs := Validate(old, cat); len(errs) != 0 {
		t.Errorf("an old version naming an env must still validate (the name is ignored): %v", errs)
	}
	b, _ := old.MarshalIndent()
	if strings.Contains(string(b), `"env"`) {
		t.Error("writing a graph back must drop env")
	}
	full := mutate(t, "software-full.json", strip)
	p := Project{HasEnv: true, ServerSlots: map[string]bool{"target": true, "playwright": true}, HasConnector: true, ConnectorVerbs: []string{"restore_point", "verify", "publish", "effect_check", "restore"}}
	if errs := Bind(full, p); len(errs) != 0 {
		t.Errorf("project with an env: %v", errs)
	}
	p.HasEnv = false
	if errs := Bind(full, p); !strings.Contains(strings.Join(errs, "\n"), "no environment") {
		t.Errorf("project without an env must be refused: %v", errs)
	}
}

// An agent's gate reads approve, send_back and escalate: that is the step's vocabulary on every seeded graph, and nowhere else.
func TestAStepAnAgentsGateReadsTakesTheGateWords(t *testing.T) {
	for name, want := range map[string]string{"software.json": "n10,n7", "software-full.json": "n10,n7", "recurring-ops.json": "n6", "check.json": "", "skeleton.json": "", "deputy-job.json": ""} {
		g := parse(t, name)
		var got []string
		for _, n := range g.Nodes {
			if g.ReadByGate(n.ID) {
				got = append(got, n.ID)
				if w := g.VerdictsAfter(n.ID); !slices.Equal(w, GateWords) {
					t.Errorf("%s %s: words %v", name, n.ID, w)
				}
			}
		}
		slices.Sort(got)
		if s := strings.Join(got, ","); s != want {
			t.Errorf("%s: steps read by an agent's gate %q, want %q", name, s, want)
		}
	}
}

// A step judges a proposal only while a gate that asks for a diff is still ahead: an agent gate without one placed after the Build gate judges a change that was made, so its grades are taken.
func TestAGateWithoutADiffAfterTheBuildGateIsNoProposalGate(t *testing.T) {
	g := mutate(t, "software.json", func(m map[string]any) {
		cfg := map[string]any{"name": "Second look", "gate": "agent", "approver": "reviewer"}
		m["nodes"] = append(m["nodes"].([]any), map[string]any{"id": "n30", "type": "gate", "x": 0, "y": 0, "cfg": cfg})
		for _, e := range m["edges"].([]any) {
			if e := e.(map[string]any); e["from"] == "n11" && e["kind"] == "next" {
				e["to"] = "n30"
			}
		}
		m["edges"] = append(m["edges"].([]any), map[string]any{"from": "n30", "to": "n12", "kind": "next"})
	})
	if _, ok := g.ProposalGate("n30"); ok {
		t.Error("a gate after the Build gate was taken for a proposal gate")
	}
	if approver, ok := g.ProposalGate("n7"); !ok || !approver {
		t.Error("Approve proposal is no longer a proposal gate")
	}
}
