package memfake

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

func saveEnv(b Backend, name string, base int, ch environment.Change) (int, error) {
	var v int
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		var err error
		v, err = r.Environments().Save(ctx, b.Actor, name, base, ch)
		return err
	})
	return v, err
}

func formChange() environment.Change {
	return environment.Change{Limits: environment.Limits{Memory: "1g", CPUs: 1.5, Pids: 300, StateMB: 700}, Browser: true, Note: "the form",
		Egress: []environment.EgressRow{{Host: "files.example.org", AllowedIn: "rw"}, {Host: ".mirror.example.org", AllowedIn: "both"}},
		Files:  []environment.FileUse{{Secret: 7, File: "admin-password", InRO: true}}, Extra: []int64{5, 3},
		Slots: map[string]environment.SlotAnswer{"target": {Server: 4}, "playwright": {None: true}}, Skills: []string{"greet", "team/review"},
		CacheFolders: []string{"/state/go/cache"}, CacheCommand: "make warm"}
}

// A project's environment is found by the project; a save over the current version makes the next one, holding every field the form gives (the slots as a whole set,
// so a slot left out is no longer answered) and keeping the image; a save on an older version, a write through Read and a missing environment are refused.
func environmentsGetSaveVersions(t *testing.T, b Backend) {
	b.PutProject(t, "demo")
	name, err := b.UoW.Read().Environments().OfProject(bg, "demo")
	if err != nil || name != "demo" {
		t.Fatalf("OfProject: %q %v", name, err)
	}
	before, err := b.UoW.Read().Environments().Get(bg, name)
	if err != nil || before.Kind != environment.KindProject || before.Project != "demo" || before.Version < 1 || before.Image.Ref == "" {
		t.Fatalf("Get: %v %+v", err, before)
	}
	ch := formChange()
	v, err := saveEnv(b, name, before.Version, ch)
	if err != nil || v != before.Version+1 {
		t.Fatalf("Save: %d %v", v, err)
	}
	got, _ := b.UoW.Read().Environments().Get(bg, name)
	want := before
	want.Version, want.Limits, want.Browser, want.Dangerous, want.Note = v, ch.Limits, true, false, "the form"
	want.Egress, want.Files, want.Extra, want.Slots, want.Skills = ch.Egress, ch.Files, ch.Extra, ch.Slots, ch.Skills
	want.CacheFolders, want.CacheCommand = ch.CacheFolders, ch.CacheCommand
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read back\n got %+v\nwant %+v", got, want)
	}
	if vs, err := b.UoW.Read().Environments().Versions(bg, name, 2); err != nil || len(vs) != 2 || vs[0].Version != v || vs[0].Note != "the form" || vs[1].Version != v-1 {
		t.Fatalf("Versions: %v %+v", err, vs)
	}
	ch.Slots = map[string]environment.SlotAnswer{"target": {Server: 4}}
	ch.Pin = &environment.Pin{Ref: "localhost/next", Digest: "sha256:next", Tools: []string{"playwright"}}
	if _, err := saveEnv(b, name, v, ch); err != nil {
		t.Fatal(err)
	}
	got, _ = b.UoW.Read().Environments().Get(bg, name)
	if !reflect.DeepEqual(got.Slots, ch.Slots) || !reflect.DeepEqual(got.Image, environment.Image{Ref: "localhost/next", Digest: "sha256:next", Carried: []string{"playwright"}}) {
		t.Fatalf("a slot left out stays answered, or the pin is not kept: %+v %+v", got.Slots, got.Image)
	}
	if _, err := saveEnv(b, name, v, formChange()); refusalCode(err) != 409 {
		t.Fatalf("a save on version %d after %d: %v", v, v+1, err)
	}
	if again, _ := b.UoW.Read().Environments().Get(bg, name); again.Version != v+1 || len(again.Slots) != 1 {
		t.Fatalf("the refused save changed %+v", again)
	}
	if _, err := b.UoW.Read().Environments().Save(bg, b.Actor, name, v+1, formChange()); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("a save through Read: %v", err)
	}
	if _, err := b.UoW.Read().Environments().Get(bg, "nope"); refusalCode(err) != 404 {
		t.Fatalf("a missing environment: %v", err)
	}
	if _, err := b.UoW.Read().Environments().OfProject(bg, "nope"); refusalCode(err) != 404 {
		t.Fatalf("a missing project: %v", err)
	}
}

// The system project's environment is found by the project's kind: an ordinary project's is never it, none is a 404 refusal (a store seeded with the system project has it already, and
// then only the second half holds), and once the system project is there its environment is named, with the project's kind and slug on its read.
func environmentsOfSystem(t *testing.T, b Backend) {
	demo := b.PutProject(t, "demo")
	demoEnv, err := b.UoW.Read().Environments().OfProject(bg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if name, err := b.UoW.Read().Environments().OfSystem(bg); err == nil {
		if name == demoEnv {
			t.Fatalf("OfSystem named the environment of the ordinary project %s", demo.Project)
		}
	} else if refusalCode(err) != 404 {
		t.Fatalf("no system project: %v", err)
	}
	sys := b.PutSystem(t, "ao")
	name, err := b.UoW.Read().Environments().OfSystem(bg)
	if err != nil || name == demoEnv {
		t.Fatalf("OfSystem: %q %v", name, err)
	}
	cur, err := b.UoW.Read().Environments().Get(bg, name)
	if err != nil || cur.ProjectKind != environment.SystemProject || cur.Kind != environment.KindProject || cur.Project != sys.Project {
		t.Fatalf("the system environment: %+v %v (the system project is %s)", cur, err, sys.Project)
	}
}

// Two saves opened on one version at the same time: one is kept, the other is refused with "saved meanwhile", never a second version n+1 or an error of another kind.
func environmentsConcurrentSave(t *testing.T, b Backend) {
	b.PutProject(t, "demo")
	cur, _ := b.UoW.Read().Environments().Get(bg, "demo")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = saveEnv(b, "demo", cur.Version, formChange()) }()
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || refusalCode(errs[0])+refusalCode(errs[1]) != 409 {
		t.Fatalf("two saves on version %d: %v / %v", cur.Version, errs[0], errs[1])
	}
	if got, _ := b.UoW.Read().Environments().Get(bg, "demo"); got.Version != cur.Version+1 {
		t.Fatalf("version %d after two saves on %d", got.Version, cur.Version)
	}
}

// The form reads the agent nodes of the project's current workflow in graph order, with the slots each asks for, and the current version of each agent they run.
func environmentsWorkflow(t *testing.T, b Backend) {
	nodes := []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target", "project_memory"}},
		{ID: "n8", Name: "Build", Agent: "engineer", Mode: "rw", Slots: []string{"target", "playwright"}}}
	b.PutWorkflow(t, "demo", nodes)
	role := environment.AgentRole{Name: "architect", Harness: "h-contract", HarnessVersion: "1.2", Proven: true, Provider: "p-contract", Model: "m1", Skills: []string{"greet"}}
	b.PutAgentRole(t, role)
	got, agents, err := b.UoW.Read().Environments().Workflow(bg, "demo")
	if err != nil || !reflect.DeepEqual(got, nodes) || !reflect.DeepEqual(agents, []environment.AgentRole{role}) {
		t.Fatalf("Workflow: %v\n%+v\n%+v", err, got, agents)
	}
	if _, _, err := b.UoW.Read().Environments().Workflow(bg, "nope"); refusalCode(err) != 404 {
		t.Fatalf("a missing project: %v", err)
	}
}

// A would-be run of a step reads the project's current environment, the step's agent version (its harness and role skills) and every server, so Compose gives the plan the
// grant would record: the slot's server with its reason, the skills of the role then the environment's, and an unanswered slot as a problem. A step the workflow does not have is
// an error, and the plan of a run that is not there a 404.
func environmentsPlanInputs(t *testing.T, b Backend) {
	b.PutProject(t, "demo")
	srv := b.PutServer(t, integrations.ToolServer{Name: "plan-site", Transport: "http", URL: "http://127.0.0.1:9/mcp"})
	b.PutWorkflow(t, "demo", []environment.WorkflowNode{{ID: "n8", Name: "Build", Agent: "engineer", Mode: "rw", Slots: []string{"target", "browser", "project_memory"}}})
	b.PutAgentRole(t, environment.AgentRole{Name: "engineer", Harness: "h-plan", HarnessVersion: "2.0", Proven: true, Provider: "p-plan", Model: "m1", Skills: []string{"greet"}})
	name, err := b.UoW.Read().Environments().OfProject(bg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := b.UoW.Read().Environments().Get(bg, name)
	ch := formChange()
	ch.Files, ch.Extra, ch.Skills, ch.Slots = nil, nil, []string{"team/review", "greet"}, map[string]environment.SlotAnswer{}
	if _, err := addTarget(t, b, "demo", "plan-site", true, srv.ID); err != nil { // the project's target answers the slot target
		t.Fatal(err)
	}
	v, err := saveEnv(b, name, cur.Version, ch)
	if err != nil {
		t.Fatal(err)
	}
	in, err := b.UoW.Read().Environments().PlanInputs(bg, "demo", "n8")
	if err != nil {
		t.Fatal(err)
	}
	p := environment.Compose(in)
	wantSkills := []environment.SkillUse{{Name: "greet", Why: environment.WhyRole}, {Name: "team/review", Why: environment.WhyProject}}
	if p.Node != "n8" || p.Mode != "rw" || p.EnvVersion != v || p.Harness != "h-plan 2.0" || !reflect.DeepEqual(p.Skills, wantSkills) || len(p.Targets) != 1 || p.Targets[0].ID != srv.ID || p.Targets[0].Access != "rw" {
		t.Fatalf("the plan of n8: %+v", p)
	}
	if len(p.Tools) == 0 || p.Tools[0].Name != "plan-site" || p.Tools[0].Why != environment.WhyTarget("plan-site", "n8") {
		t.Fatalf("the slot's server is not the first tool: %+v", p.Tools)
	}
	if got := p.Names(environment.ProblemSlot); !reflect.DeepEqual(got, []string{"browser"}) {
		t.Fatalf("unanswered slots: %v (%+v)", got, p.Problems)
	}
	if _, err := b.UoW.Read().Environments().PlanInputs(bg, "demo", "n99"); err == nil {
		t.Fatal("a step the workflow does not have gives inputs")
	}
	if _, err := b.UoW.Read().Environments().Recorded(bg, 1<<40); refusalCode(err) != 404 {
		t.Fatalf("the plan of a run that is not there: %v", err)
	}
}

// A run with no card of an agent (a chat, a check) reads the project's current environment (an empty project: the system project's), the agent's current version and every server,
// and no node: what Compose gives it is the environment's own servers, every http all-runs server and the agent's own, and never a slot's answer (no node asks for a slot) or another
// agent's own server. An agent or a project that is not there is an error.
func environmentsCardLessPlanInputs(t *testing.T, b Backend) {
	sys := b.PutSystem(t, "ao")
	b.PutProject(t, "demo")
	srv := func(s integrations.ToolServer) int64 {
		s.Transport, s.URL = "http", "http://127.0.0.1:9/mcp"
		return b.PutServer(t, s).ID
	}
	ticked, every := srv(integrations.ToolServer{Name: "card-ticked"}), srv(integrations.ToolServer{Name: "card-every", AllRuns: true})
	slotted, own := srv(integrations.ToolServer{Name: "card-slotted"}), srv(integrations.ToolServer{Name: "card-own", OwnerAgent: "engineer"})
	srv(integrations.ToolServer{Name: "card-theirs", OwnerAgent: "architect"})
	// the store makes an owner agent with its server, so the roles come after
	b.PutAgentRole(t, environment.AgentRole{Name: "engineer", Harness: "h-card", HarnessVersion: "1.0", Proven: true, Provider: "p-card", Model: "m1"})
	b.PutAgentRole(t, environment.AgentRole{Name: "architect", Harness: "h-card2", HarnessVersion: "1.0", Proven: true, Provider: "p-card", Model: "m1"})
	name, err := b.UoW.Read().Environments().OfSystem(bg)
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := b.UoW.Read().Environments().Get(bg, name)
	ch := formChange()
	ch.Files, ch.Extra, ch.Slots = nil, []int64{ticked}, map[string]environment.SlotAnswer{"target": {Server: slotted}}
	if _, err := saveEnv(b, name, cur.Version, ch); err != nil {
		t.Fatal(err)
	}
	why := func(project string) map[string]string {
		in, err := b.UoW.Read().Environments().CardLessPlanInputs(bg, project, "engineer", "ro")
		if err != nil {
			t.Fatal(err)
		}
		if !in.CardLess || in.Node != "" || in.Agent == 0 || in.Harness != "h-card 1.0" {
			t.Fatalf("the inputs of a run with no card: %+v", in)
		}
		out := map[string]string{}
		for _, u := range environment.Compose(in).Tools {
			out[u.Name] = u.Why
		}
		return out
	}
	want := map[string]string{"card-ticked": environment.WhyEnv, "card-every": environment.WhyEveryRun, "card-own": environment.WhyOwn}
	if got := why(""); !reflect.DeepEqual(got, want) {
		t.Fatalf("the system project's run: %v, want %v (the slot's server is %d, own %d, every %d)", got, want, slotted, own, every)
	}
	if got := why(sys.Project); !reflect.DeepEqual(got, want) {
		t.Fatalf("the system project, by its slug: %v", got)
	}
	if got, want := why("demo"), map[string]string{"card-every": environment.WhyEveryRun, "card-own": environment.WhyOwn}; !reflect.DeepEqual(got, want) {
		t.Fatalf("demo's run: %v, want %v", got, want)
	}
	if _, err := b.UoW.Read().Environments().CardLessPlanInputs(bg, "", "nobody", "ro"); err == nil {
		t.Fatal("an agent that is not there gives inputs")
	}
	if _, err := b.UoW.Read().Environments().CardLessPlanInputs(bg, "nope", "engineer", "ro"); err == nil {
		t.Fatal("a project that is not there gives inputs")
	}
}
