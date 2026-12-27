package gate

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/report"
)

// PAR-58 A10: a gate send-back, a red CI and a conflict with main are three send-backs of the report, told apart by a field of the history, each with its step and reason.
func TestTheReportTellsAGateSendBackARedCIAndAConflictApart(t *testing.T) {
	w := NewWorld(t, Options{})
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	id := atTheGate(t, w, "sent back three ways")
	v := w.View(id)
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "the form has no way back"}); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n15", "waiting_gate")
	approve := func() {
		t.Helper()
		if err := w.ApproveGate(id); err != nil {
			t.Fatal(err)
		}
		w.Drain()
	}
	host.CI = "failure"
	approve()
	host.CI = "success"
	w.WalkTo(id, "n15", "waiting_gate")
	host.Conflict = []string{"form/contact.html"}
	approve()
	host.Conflict = nil
	w.WalkTo(id, "", "done")

	r, err := report.Load(w.Ctx, w.Pool, time.Now().Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range r.SendBacks {
		got = append(got, b.Kind+" at "+b.Step.Name+": "+b.Reason)
	}
	want := []struct{ kind, reason string }{{"gate", "the form has no way back"}, {"ci", "the CI of "}, {"conflict", "form/contact.html"}}
	if len(got) != len(want) {
		t.Fatalf("send-backs: %q", got)
	}
	for i, x := range want {
		b := r.SendBacks[i]
		if b.Kind != x.kind || !strings.Contains(b.Reason, x.reason) || b.Step.Name == "" || b.At.IsZero() || b.CardKey == "" {
			t.Errorf("send-back %d: %q, want %s with %q", i, got[i], x.kind, x.reason)
		}
	}
	t.Log(strings.Join(got, "\n"))
	var named int
	for _, s := range r.Slices {
		if s.What == report.NoStep {
			named++
		}
	}
	if named != 0 {
		t.Errorf("%d stretches of time at a step the history does not name", named)
	}
}

// A card placed again after its step was renamed keeps each stay, and the work in it, under the name it was placed with.
func TestAStayKeepsTheNameItsStepHadThen(t *testing.T) {
	w := NewWorld(t, Options{})
	defer w.Close()
	id := w.NewCard("placed twice")
	place := func(stage string) {
		t.Helper()
		if err := w.Move(id, stage); err != nil {
			t.Fatal(err)
		}
		w.Drain()
		time.Sleep(1200 * time.Millisecond)
	}
	place("build")
	place("backlog")
	renameSteps(w, agentSteps)
	place("build")

	r, err := report.Load(w.Ctx, w.Pool, time.Now().Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	worked := map[string]time.Duration{}
	for _, s := range r.Slices {
		if s.What == report.Worked {
			worked[s.Step.Name] += s.Length()
		}
	}
	if len(r.Runs) != 2 || r.Runs[0].Step.Name == r.Runs[1].Step.Name {
		t.Fatalf("want one run under the old and one under the new name: %+v", r.Runs)
	}
	for _, x := range r.Runs {
		if worked[x.Step.Name] < x.Worked()*9/10 {
			t.Errorf("%q: %v worked by step, its run worked %v", x.Step.Name, worked[x.Step.Name], x.Worked())
		}
	}
}

const (
	agentSteps = `n->>'type'='agent'`
	buildStage = `n#>>'{cfg,name}'='Build'`
)

// renameSteps saves a new version of sw's workflow in which every node that matches is "New " and its old name.
func renameSteps(w *World, which string) {
	w.X(`WITH g AS (SELECT w.id wid, cur.version+1 ver, cur.created_by, jsonb_set(cur.graph,'{nodes}',(SELECT jsonb_agg(CASE WHEN ` + which + ` THEN jsonb_set(n,'{cfg,name}',to_jsonb('New '||(n#>>'{cfg,name}'))) ELSE n END) FROM jsonb_array_elements(cur.graph->'nodes') n)) g
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE p.slug='sw'),
		v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by) SELECT wid,ver,g,md5(g::text),'renamed',created_by FROM g RETURNING id,workflow_id)
		UPDATE ao.workflows w SET current_version_id=v.id FROM v WHERE w.id=v.workflow_id`)
}

// placedAgain places a card at build, takes it back, renames the matching nodes, and fills the place or the one agent with another card before it places it again.
func placedAgain(t *testing.T, w *World, which string) (id, other int64) {
	t.Helper()
	move := func(card int64, stage string) {
		t.Helper()
		if err := w.Move(card, stage); err != nil {
			t.Fatal(err)
		}
		w.Drain()
	}
	id = w.NewCard("placed twice")
	move(id, "build")
	move(id, "backlog")
	renameSteps(w, which)
	other = w.NewCard("in the way")
	move(other, "build")
	move(id, "build")
	return id, other
}

// stepTime sums the card's time by step name, or only the time of one kind.
func stepTime(t *testing.T, w *World, card int64, only string) (map[string]time.Duration, *report.Report) {
	t.Helper()
	r, err := report.Load(w.Ctx, w.Pool, time.Now().Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]time.Duration{}
	for _, s := range r.Slices {
		if s.Card == card && (only == "" || string(s.What) == only) {
			by[s.Step.Name] += s.Length()
		}
	}
	return by, r
}

// A hand move's row names the step's version too: a card stopped by hand while it waits for an agent, then run again, keeps its work under the new name.
func TestARunAfterAHandMoveIsCountedUnderItsStep(t *testing.T) {
	w := NewWorld(t, Options{WipLimit: 3, MaxAgents: 1})
	defer w.Close()
	id, other := placedAgain(t, w, agentSteps)
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: "blocked", Reason: "hold on"}); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	if err := w.Move(other, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: id, Node: w.View(id).Node}); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	time.Sleep(1500 * time.Millisecond)

	worked, r := stepTime(t, w, id, string(report.Worked))
	var last time.Duration
	var name string
	for _, x := range r.Runs {
		if x.Card == id {
			name, last = x.Step.Name, x.Worked()
		}
	}
	if !strings.HasPrefix(name, "New ") || last < time.Second || worked[name] < last*9/10 {
		t.Errorf("the run at %q worked %v, the steps say %v", name, last, worked)
	}
}

// A card placed again after its stage was renamed waits for a place under the new name.
func TestAWaitForAPlaceIsCountedUnderTheStagesName(t *testing.T) {
	w := NewWorld(t, Options{WipLimit: 1})
	defer w.Close()
	id, _ := placedAgain(t, w, buildStage)
	time.Sleep(1500 * time.Millisecond)
	if by, _ := stepTime(t, w, id, ""); by["New Build"] < 1200*time.Millisecond {
		t.Errorf("time by step: %v, want the wait under New Build", by)
	}
}
