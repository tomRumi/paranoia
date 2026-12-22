package workflows_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	wf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	svc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/pkg/service/workflows/memfake"
)

var ctx = context.Background()

func empty(t *testing.T) *graph.Graph {
	t.Helper()
	g, err := graph.Parse([]byte(wf.EmptyGraph))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// renamed is the empty graph with its trigger renamed: a different graph that passes every rule.
func renamed(t *testing.T, name string) *graph.Graph {
	g := empty(t)
	g.Nodes[0].Cfg.Name = name
	return g
}

func setup(t *testing.T) (*svc.Service, *memfake.Store) {
	st := memfake.New()
	st.AddTemplate("software", "Software", empty(t))
	return &svc.Service{UoW: st, Ask: st}, st
}

func refusal(t *testing.T, err error) wf.Refusal {
	t.Helper()
	var r wf.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("want a refusal, got %v", err)
	}
	return r
}

func TestNewRules(t *testing.T) {
	s, st := setup(t)
	for _, c := range []struct{ slug, name, want string }{
		{"x", "", "needs a short name"},
		{"Bad Name", "", "needs a short name"},
		{"project-x", "", "cannot start with project-"},
		{"software", "", "The name software is taken."},
		{"", "!!", "needs a short name"},
	} {
		_, err := s.New(ctx, 7, c.slug, c.name, "")
		if r := refusal(t, err); !strings.Contains(r.Text, c.want) {
			t.Errorf("%q/%q: %q, want %q", c.slug, c.name, r.Text, c.want)
		}
	}
	if len(st.History()) != 0 {
		t.Fatalf("a refused New wrote history: %v", st.History())
	}
	slug, err := s.New(ctx, 7, "", "My Flow 2", "")
	if err != nil || slug != "my-flow-2" {
		t.Fatalf("slug from the name: %q %v", slug, err)
	}
	h := st.History()
	if len(h) != 1 || h[0].Action != "workflow.created" || h[0].Kind != "config" || h[0].Actor != 7 || h[0].Link != "/workflows/my-flow-2/versions" {
		t.Fatalf("history: %+v", h)
	}
	if n, _ := st.Note("my-flow-2", 1); n != "a new workflow" {
		t.Fatalf("note %q", n)
	}
}

func TestNewNeedsAnActor(t *testing.T) {
	s, _ := setup(t)
	if _, err := s.New(ctx, 0, "abc", "", ""); err == nil {
		t.Fatal("a change without an actor was accepted")
	}
}

func TestDuplicate(t *testing.T) {
	s, st := setup(t)
	if _, err := s.New(ctx, 1, "copy", "", "nope"); !errors.Is(err, wf.ErrNoWorkflow) {
		t.Fatalf("a missing source: %v", err)
	}
	if _, err := s.New(ctx, 1, "copy", "", "software"); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.Note("copy", 1); n != "duplicate of software version 1" {
		t.Fatalf("note %q", n)
	}
	if h := st.History(); h[0].Action != "workflow.duplicated" {
		t.Fatalf("history %+v", h)
	}
	st.AddTemplate("bare", "Bare", nil)
	if r := refusal(t, func() error { _, err := s.New(ctx, 1, "c2", "", "bare"); return err }()); r.Text != "This workflow has no version to copy." {
		t.Fatal(r.Text)
	}
}

func TestSaveRules(t *testing.T) {
	s, st := setup(t)
	base := st.CurrentID("software")
	_, err := s.Save(ctx, 3, "software", base, "", empty(t))
	if r := refusal(t, err); r.Text != "Nothing changed: version 1 is this graph already." {
		t.Fatal(r.Text)
	}
	if _, err := s.Save(ctx, 3, "software", base+99, "", renamed(t, "A")); !refusal(t, err).Stale {
		t.Fatal("a save on another version was not stale")
	}
	ver, err := s.Save(ctx, 3, "software", base, "  ", renamed(t, "A"))
	if err != nil || ver != 2 {
		t.Fatalf("save: %d %v", ver, err)
	}
	if n, _ := st.Note("software", 2); n != "saved in the designer" {
		t.Fatalf("default note %q", n)
	}
	// the same base again is now stale: version 2 was saved meanwhile
	_, err = s.Save(ctx, 3, "software", base, "", renamed(t, "B"))
	if r := refusal(t, err); !r.Stale || !strings.Contains(r.Text, "version 2 was saved meanwhile") {
		t.Fatalf("%+v", r)
	}
	h := st.History()
	if len(h) != 1 || h[0].Action != "workflow.saved" || h[0].Actor != 3 || !strings.Contains(string(h[0].Before), `"version":1`) || !strings.Contains(string(h[0].After), `"version":2`) {
		t.Fatalf("history %+v", h)
	}
	if _, err := s.Save(ctx, 3, "nope", 0, "", empty(t)); !errors.Is(err, wf.ErrNoWorkflow) {
		t.Fatalf("%v", err)
	}
}

func TestSaveChecksTheGraphAndTheBoundProjects(t *testing.T) {
	s, st := setup(t)
	g := empty(t)
	g.Nodes = g.Nodes[:1] // no Done stage: the graph's own rules refuse it
	_, err := s.Save(ctx, 1, "software", st.CurrentID("software"), "", g)
	if r := refusal(t, err); len(r.Findings) == 0 || !strings.HasPrefix(r.Text, "Not saved: the workflow breaks") {
		t.Fatalf("%+v", r)
	}
	st.AddProject("demo", empty(t), true, "no env")
	pw := "project-demo"
	_, err = s.Save(ctx, 1, pw, st.CurrentID(pw), "", renamed(t, "P"))
	r := refusal(t, err)
	if len(r.Findings) != 1 || r.Findings[0].Text != "demo: no env" {
		t.Fatalf("%+v", r)
	}
	if len(st.Versions(pw)) != 1 || len(st.History()) != 0 {
		t.Fatal("a refused save wrote")
	}
	if a := st.Asked(); len(a) == 0 || a[len(a)-1] != "demo" {
		t.Fatalf("the connector was not asked before the save: %v", a)
	}
}

func TestValidateWritesNothing(t *testing.T) {
	s, st := setup(t)
	st.AddProject("demo", empty(t), true, "no env")
	c, err := s.Validate(ctx, "project-demo", renamed(t, "P"))
	if err != nil || len(c.Findings) != 1 || len(c.Bound) != 1 || c.SHA256 == "" {
		t.Fatalf("%+v %v", c, err)
	}
	if len(st.Versions("project-demo")) != 1 || len(st.History()) != 0 {
		t.Fatal("validate wrote")
	}
	if _, err := s.Validate(ctx, "nope", empty(t)); !errors.Is(err, wf.ErrNoWorkflow) {
		t.Fatal(err)
	}
}

func TestSaveMoves(t *testing.T) {
	s, st := setup(t)
	base := st.CurrentID("software")
	if _, _, err := s.SaveMoves(ctx, 1, "software", base, " ", nil); refusal(t, err).Text != "Pick a role first." {
		t.Fatal(err)
	}
	_, sent, err := s.SaveMoves(ctx, 1, "software", base, "owner", []string{"done>backlog"})
	if r := refusal(t, err); r.Text != "Nothing changed: version 1 is this graph already." || sent == nil {
		t.Fatalf("%+v %v", r, sent)
	}
	ver, _, err := s.SaveMoves(ctx, 1, "software", base, "owner", []string{"done>backlog", "done>blocked"})
	if err != nil || ver != 2 {
		t.Fatalf("%d %v", ver, err)
	}
	if n, _ := st.Note("software", 2); n != "who may move: owner" {
		t.Fatal(n)
	}
	if h := st.History(); h[len(h)-1].Action != "workflow.moves" {
		t.Fatalf("%+v", h)
	}
}

func TestRestore(t *testing.T) {
	s, st := setup(t)
	v1 := st.CurrentID("software")
	if _, err := s.Save(ctx, 1, "software", v1, "", renamed(t, "A")); err != nil {
		t.Fatal(err)
	}
	base := st.CurrentID("software")
	if r := refusal(t, func() error { _, err := s.Restore(ctx, 1, "software", base, 9); return err }()); r.Text != "There is no version 9." {
		t.Fatal(r.Text)
	}
	ver, err := s.Restore(ctx, 1, "software", base, 1)
	if err != nil || ver != 3 {
		t.Fatalf("%d %v", ver, err)
	}
	if n, _ := st.Note("software", 3); n != "restored version 1" {
		t.Fatal(n)
	}
	if _, err := s.Restore(ctx, 1, "software", v1, 1); !refusal(t, err).Stale {
		t.Fatal("a restore on an old base was not stale")
	}
	if h := st.History(); h[len(h)-1].Action != "workflow.restored" {
		t.Fatalf("%+v", h)
	}
}

func TestUpdateFromTemplate(t *testing.T) {
	s, st := setup(t)
	st.AddProject("demo", renamed(t, "P"), false)
	if _, err := s.Save(ctx, 1, "software", st.CurrentID("software"), "", renamed(t, "T2")); err != nil {
		t.Fatal(err)
	}
	pw, tid := "project-demo", st.CurrentID("software")
	if _, _, err := s.UpdateFromTemplate(ctx, 1, "none", "software", 0, tid); !errors.Is(err, wf.ErrNoProject) {
		t.Fatal(err)
	}
	if _, _, err := s.UpdateFromTemplate(ctx, 1, "demo", "ghost", st.CurrentID(pw), tid); refusal(t, err).Text != "There is no template ghost." {
		t.Fatal(err)
	}
	if _, _, err := s.UpdateFromTemplate(ctx, 1, "demo", pw, st.CurrentID(pw), tid); refusal(t, err).Text != "There is no template "+pw+"." {
		t.Fatal("a project's own workflow was taken as a template")
	}
	_, _, err := s.UpdateFromTemplate(ctx, 1, "demo", "software", st.CurrentID(pw), tid-1)
	if r := refusal(t, err); !r.Stale || !strings.HasPrefix(r.Text, "Not updated: the template software is at version 2 now.") {
		t.Fatalf("%+v", r)
	}
	if _, _, err := s.UpdateFromTemplate(ctx, 1, "demo", "software", st.CurrentID(pw)+5, tid); !refusal(t, err).Stale {
		t.Fatal("a stale project base was accepted")
	}
	ver, ws, err := s.UpdateFromTemplate(ctx, 1, "demo", "software", st.CurrentID(pw), tid)
	if err != nil || ver != 2 || ws != pw {
		t.Fatalf("%d %s %v", ver, ws, err)
	}
	if n, from := st.Note(pw, 2); n != "from template software v2" || from != tid {
		t.Fatalf("%q %d", n, from)
	}
	if h := st.History(); h[len(h)-1].Action != "workflow.from_template" {
		t.Fatalf("%+v", h)
	}
	v, err := s.UpdateView(ctx, "demo", "")
	if err != nil || v.Pick != "software" || v.T == nil || v.Copied == nil || v.W.Newer() {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestReadsAndMeta(t *testing.T) {
	s, st := setup(t)
	st.AddAgent("engineer", "dev")
	st.AddSlot("db")
	m := s.MetaFor(ctx, empty(t))
	if strings.Join(m.Agents, ",") != "engineer" || !strings.Contains(strings.Join(m.Roles, ","), "dev") || !strings.Contains(strings.Join(m.Servers, ","), "db") {
		t.Fatalf("%+v", m)
	}
	ts, _ := s.Templates(ctx)
	if len(ts) != 1 || ts[0].Slug != "software" || ts[0].G == nil {
		t.Fatalf("%+v", ts)
	}
	if _, err := s.ProjectWorkflow(ctx, "x"); !errors.Is(err, wf.ErrNoProject) {
		t.Fatal(err)
	}
	x, _ := s.Workflow(ctx, "software")
	if used, n := s.Header(ctx, &x); len(used) != 0 || n != 1 {
		t.Fatal(used, n)
	}
}

func TestReadOnlyUnitRefusesWrites(t *testing.T) {
	_, st := setup(t)
	if _, _, err := st.Read().Workflows().Create(ctx, "x", "x"); err == nil {
		t.Fatal("a write on Read succeeded")
	}
}

func TestNoNestedUnit(t *testing.T) {
	_, st := setup(t)
	err := st.Do(ctx, func(c context.Context, _ wf.Repos) error {
		return st.Do(c, func(context.Context, wf.Repos) error { return nil })
	})
	if err == nil {
		t.Fatal("a nested unit was accepted")
	}
}
