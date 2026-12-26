package engine_test

// Steps decided per card (PAR-56), on a workflow without connectors: architect with its owner gate, designer and engineer (both write), code check, tester and ITSEC.

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

const perCardGraph = `{"schema":1,
 "implicit":{"backlog":{"key":"backlog","name":"Backlog","owners":["owner"]},"blocked":{"key":"blocked","name":"Blocked"}},
 "nodes":[
  {"id":"n1","type":"trigger","cfg":{"name":"Card placed","kind":"owner_places"}},
  {"id":"ref","type":"stage","cfg":{"key":"refinement","name":"Refinement","icon":"build","kind":"work","owners":["architect"],"waits_children":true}},
  {"id":"a1","type":"agent","cfg":{"name":"Write scope","agent":"architect","mode":"ro","runs":"per_card","needed_when":"the change needs a design"}},
  {"id":"g1","type":"gate","cfg":{"name":"Refinement gate","gate":"owner","goes_with_step":true,"evidence":[{"kind":"report","label":"Report on the card","required":false}]}},
  {"id":"b","type":"stage","cfg":{"key":"build","name":"Build","icon":"build","kind":"work","owners":["engineer"],"wip":true}},
  {"id":"d1","type":"agent","cfg":{"name":"Design","agent":"deputy-owner","mode":"rw","runs":"per_card"}},
  {"id":"e1","type":"agent","cfg":{"name":"Implement","agent":"engineer","mode":"rw","runs":"per_card"}},
  {"id":"r1","type":"agent","cfg":{"name":"Check the change","agent":"reviewer","mode":"ro"}},
  {"id":"g2","type":"gate","cfg":{"name":"Build gate","gate":"agent","approver":"reviewer","consumes":"r1","evidence":[{"kind":"report","label":"Report on the card","required":false}]}},
  {"id":"q","type":"stage","cfg":{"key":"qa","name":"QA","icon":"test","kind":"work","owners":["tester"],"wip":true}},
  {"id":"t1","type":"agent","cfg":{"name":"Test","agent":"tester","mode":"ro","runs":"per_card"}},
  {"id":"c1","type":"condition","cfg":{"name":"QA result","on":"verdict","values":["pass","bug"]}},
  {"id":"s1","type":"agent","cfg":{"name":"ITSEC","agent":"researcher","mode":"ro","runs":"per_card"}},
  {"id":"c2","type":"condition","cfg":{"name":"ITSEC result","on":"verdict","values":["pass","bug"]}},
  {"id":"done","type":"stage","cfg":{"key":"done","name":"Done","icon":"done","kind":"done","owners":[]}}
 ],
 "edges":[
  {"from":"n1","to":"ref","kind":"next"},{"from":"ref","to":"a1","kind":"next"},{"from":"a1","to":"g1","kind":"next"},{"from":"g1","to":"b","kind":"next"},{"from":"g1","to":"ref","kind":"back"},
  {"from":"b","to":"d1","kind":"next"},{"from":"d1","to":"e1","kind":"next"},{"from":"e1","to":"r1","kind":"next"},{"from":"r1","to":"g2","kind":"next"},{"from":"g2","to":"q","kind":"next"},{"from":"g2","to":"e1","kind":"back"},
  {"from":"q","to":"t1","kind":"next"},{"from":"t1","to":"c1","kind":"next"},{"from":"c1","to":"s1","kind":"pass"},{"from":"c1","to":"e1","kind":"bug","loop":true},
  {"from":"s1","to":"c2","kind":"next"},{"from":"c2","to":"done","kind":"pass"},{"from":"c2","to":"e1","kind":"bug","loop":true}
 ],
 "moves":{"owner":[["backlog","refinement"],["refinement","backlog"],["build","backlog"],["qa","backlog"]]}}`

// perCardRig: the demo project on perCardGraph; the reviewer answers `review`.
func perCardRig(t *testing.T, review string) *rig {
	t.Helper()
	r := newRig(t, engine.Config{})
	g, err := graph.Parse([]byte(perCardGraph))
	if err != nil {
		t.Fatal(err)
	}
	if errs := graph.Validate(g, graph.Catalog{}); len(errs) > 0 {
		t.Fatal(errs)
	}
	r.exec(`UPDATE ao.projects SET wip_limit=50, max_agents=50`)
	r.newVersion(perCardGraph)
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		v := "pass"
		if s.Node == "r1" {
			v = review
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: fmt.Sprintf(`{"verdict":%q,"summary":"s"}`, v)}
	}
	return r
}

func (r *rig) newVersion(graph string) {
	r.t.Helper()
	r.exec(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
		SELECT w.id, cur.version+1, $1::jsonb, md5($1::text), 'per card', cur.created_by FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id
		WHERE p.slug='demo' RETURNING id, workflow_id) UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`, graph)
}

func (r *rig) choose(card int64, off ...string) {
	r.t.Helper()
	err := (&store.Cards{DB: r.pool}).SetSteps(r.ctx, r.key(card), off, map[string]string{"a1": "it is one line"}, "a small card", contract.ActorID(r.user))
	if err != nil {
		r.t.Fatal(err)
	}
}

// finish approves the owner gate as often as the card waits there, until it is Done.
func (r *rig) finish(card int64) {
	r.t.Helper()
	r.waitFor("the card to reach Done", 30*time.Second, func() bool {
		v := r.view(card)
		if v.State == "waiting_gate" && v.Node == "g1" {
			r.approve(card)
		}
		if v.State == "blocked" {
			r.t.Fatalf("blocked: %+v", v)
		}
		return v.State == "done"
	})
}

func (r *rig) ranAt(card int64, node string) int {
	return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id=$2`, card, node)
}

func (r *rig) skipped(card int64) int {
	return r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='step.skipped' AND summary LIKE '%left out for this card: a small card'`, card)
}

func TestACardRunsWithoutTheStepsLeftOut(t *testing.T) {
	r := perCardRig(t, "pass")
	steps := []string{"a1", "d1", "e1", "t1", "s1"}
	for _, off := range [][]string{nil, {"a1"}, {"d1"}, {"e1"}, {"t1"}, {"s1"}, {"a1", "d1", "t1", "s1"}} {
		id := r.card("demo", "without "+strings.Join(off, " "))
		if off != nil {
			r.choose(id, off...)
		}
		if err := r.move(id, "refinement"); err != nil {
			t.Fatal(err)
		}
		r.finish(id)
		left := map[string]bool{}
		for _, s := range off {
			left[s] = true
		}
		for _, s := range append(steps, "r1") {
			if got := r.ranAt(id, s); left[s] != (got == 0) {
				t.Errorf("without %v: %d runs at %s", off, got, s)
			}
		}
		if n := r.skipped(id); n != len(off) {
			t.Errorf("without %v: %d history lines", off, n)
		}
		if asked := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='g1'`, id); (asked == 0) != left["a1"] {
			t.Errorf("without %v: the Refinement gate was passed %d times", off, asked)
		}
	}
}

func TestASendBackNobodyCanActOnGoesToTheBacklog(t *testing.T) {
	r := perCardRig(t, "fail")
	id := r.card("demo", "sent back")
	r.choose(id, "a1", "e1")
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the card to go back", 30*time.Second, func() bool { v := r.view(id); return v.Stage == "backlog" && v.State == "idle" })
	if n := r.ranAt(id, "r1"); n != 1 {
		t.Errorf("the code check ran %d times on the same work", n)
	}
}

func TestAStepWhoseWordsChangedRunsAgain(t *testing.T) {
	r := perCardRig(t, "pass")
	id := r.card("demo", "old answer")
	r.choose(id, "a1")
	r.newVersion(strings.Replace(perCardGraph, "the change needs a design", "the change touches two places", 1))
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	r.finish(id)
	if r.ranAt(id, "a1") != 1 || r.skipped(id) != 0 {
		t.Error("the step whose words changed did not run")
	}
}

func TestOnlyABacklogCardIsChosen(t *testing.T) {
	r := perCardRig(t, "pass")
	cards := &store.Cards{DB: r.pool}
	id := r.card("demo", "started")
	key := r.key(id)
	for name, x := range map[string]struct {
		off    []string
		reason string
		want   string
	}{
		"no reason":  {[]string{"t1"}, " ", "Say why"},
		"no answer":  {[]string{"a1"}, "r", "needed when"},
		"fixed step": {[]string{"r1"}, "r", "no step r1"},
		"long text":  {[]string{"t1"}, strings.Repeat("é", 2001), "2000 characters"},
	} {
		if err := cards.SetSteps(r.ctx, key, x.off, nil, x.reason, contract.ActorID(r.user)); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := cards.SetSteps(r.ctx, "DEMO-x", []string{"t1"}, nil, "r", contract.ActorID(r.user)); err == nil || err.Error() != "No such card." {
		t.Errorf("a key without a number: %v", err)
	}
	closed := r.card("demo", "closed")
	if err := cards.Close(r.ctx, r.key(closed), "unwanted", "", "", contract.ActorID(r.user), "owner"); err != nil {
		t.Fatal(err)
	}
	if err := cards.SetSteps(r.ctx, r.key(closed), []string{"t1"}, nil, "r", contract.ActorID(r.user)); err == nil || !strings.Contains(err.Error(), "is closed") {
		t.Errorf("a closed card: %v", err)
	}
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	if err := cards.SetSteps(r.ctx, key, []string{"t1"}, nil, "r", contract.ActorID(r.user)); err == nil || !strings.Contains(err.Error(), "backlog") {
		t.Errorf("after Start: %v", err)
	}
}

// The parent leaves Refinement without an architect and without its gate, and still waits for its subtasks; each subtask runs its own choice.
func TestSubtasksWaitedForWithoutTheGateRunTheirOwnChoice(t *testing.T) {
	r := perCardRig(t, "pass")
	parent, kid := r.card("demo", "parent"), r.card("demo", "kid")
	r.exec(`UPDATE ao.cards SET parent_card_id=$2, child_position=1 WHERE id=$1`, kid, parent)
	r.choose(parent, "a1")
	r.choose(kid, "t1")
	if err := r.move(parent, "refinement"); err != nil {
		t.Fatal(err)
	}
	r.waitFor("both to be Done", 40*time.Second, func() bool { return r.view(parent).State == "done" && r.view(kid).State == "done" })
	if r.ranAt(kid, "t1") != 0 || r.skipped(kid) != 1 || r.ranAt(kid, "s1") != 1 {
		t.Errorf("the subtask's choice was not applied")
	}
	if r.ranAt(parent, "e1") != 0 || r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.waits_children'`, parent) != 1 {
		t.Errorf("the parent did not wait for its subtask")
	}
}

func TestAQABugStillGoesToImplementOnAnUnchosenCard(t *testing.T) {
	r := perCardRig(t, "approve")
	bugs := 1
	var mu sync.Mutex
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		defer mu.Unlock()
		v := "pass"
		switch {
		case s.Node == "r1":
			v = "approve"
		case s.Node == "t1" && bugs > 0:
			v, bugs = "bug", bugs-1
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: fmt.Sprintf(`{"verdict":%q,"summary":"s"}`, v)}
	}
	id := r.card("demo", "one bug")
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	r.finish(id)
	for node, want := range map[string]int{"a1": 1, "d1": 1, "e1": 2, "r1": 2, "t1": 2, "s1": 1} {
		if got := r.ranAt(id, node); got != want {
			t.Errorf("%d runs at %s, want %d", got, node, want)
		}
	}
}

func TestTheCodeCheckEscalatesToTheOwnerWithoutTheTester(t *testing.T) {
	r := perCardRig(t, "escalate")
	id := r.card("demo", "unsure")
	r.choose(id, "a1", "t1")
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the owner to be asked", 30*time.Second, func() bool { v := r.view(id); return v.State == "waiting_gate" && v.Node == "g2" })
	r.approve(id)
	r.waitState(id, "done", 30*time.Second)
	if r.ranAt(id, "t1") != 0 {
		t.Error("the tester ran")
	}
}

func TestAChoiceThatLeavesWorkUncheckedIsRefusedAtSetAndAtStart(t *testing.T) {
	r := perCardRig(t, "approve")
	cards := &store.Cards{DB: r.pool}
	set := func(id int64) error {
		return cards.SetSteps(r.ctx, r.key(id), []string{"d1"}, nil, "r", contract.ActorID(r.user))
	}
	// the engineer's own code check: no save accepts it, the choice and Start must not either
	own := strings.Replace(perCardGraph, `"approver":"reviewer"`, `"approver":"engineer"`, 1)
	chosen, late := r.card("demo", "chosen before"), r.card("demo", "chosen after")
	if err := set(chosen); err != nil {
		t.Fatal(err)
	}
	r.newVersion(own)
	if err := set(late); err == nil || !strings.Contains(err.Error(), "without a check by another agent") {
		t.Errorf("at set: %v", err)
	}
	if err := r.move(chosen, "refinement"); err == nil || !strings.Contains(err.Error(), "without a check by another agent") {
		t.Errorf("at Start: %v", err)
	}
}

// The fake runner records no grades, so it writes the code check's here; who may grade is the broker's test (pkg/broker/percard_test.go).
func TestWithoutTheTesterTheCodeChecksGradeMakesTheCardDone(t *testing.T) {
	r := perCardRig(t, "approve")
	id := r.card("demo", "graded by the code check")
	r.exec(`UPDATE ao.card_criteria SET passed=NULL, set_by=NULL, set_at=NULL WHERE card=$1`, id)
	r.choose(id, "a1", "t1")
	script := r.fl.Script
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		if s.Node == "r1" {
			if _, err := r.pool.Exec(r.ctx, `UPDATE ao.card_criteria SET passed=true, set_by='reviewer', set_at=now() WHERE card=$1`, id); err != nil {
				t.Error(err)
			}
		}
		return script(s)
	}
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "done", 30*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind IN ('approval','question')`, id); n != 0 {
		t.Errorf("the owner was asked %d times", n)
	}
}

// An owner's gate that stays between the left-out tester and the condition that reads it: the condition goes with the tester, so the card does not block on the reviewer's word.
func TestAConditionGoesWithTheStepItReadsBehindAGateThatStays(t *testing.T) {
	r := perCardRig(t, "pass")
	gated := strings.NewReplacer(
		`{"id":"c1",`, `{"id":"g3","type":"gate","cfg":{"name":"Read the QA report","gate":"owner","evidence":[{"kind":"report","label":"Report on the card","required":false}]}},
  {"id":"c1",`,
		`{"from":"t1","to":"c1","kind":"next"},`, `{"from":"t1","to":"g3","kind":"next"},{"from":"g3","to":"c1","kind":"next"},{"from":"g3","to":"q","kind":"back"},`,
	).Replace(perCardGraph)
	g, err := graph.Parse([]byte(gated))
	if err != nil {
		t.Fatal(err)
	}
	if errs := graph.Validate(g, graph.Catalog{}); len(errs) > 0 {
		t.Fatal(errs)
	}
	r.newVersion(gated)
	id := r.card("demo", "gate stays")
	r.choose(id, "t1")
	if err := r.move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	approved := map[string]bool{}
	r.waitFor("the card to reach Done", 30*time.Second, func() bool {
		v := r.view(id)
		if v.State == "waiting_gate" && !approved[v.Node] {
			approved[v.Node] = true
			r.approve(id)
		}
		if v.State == "blocked" {
			t.Fatalf("blocked: %+v", v)
		}
		return v.State == "done"
	})
	if !approved["g3"] || r.ranAt(id, "t1") != 0 {
		t.Errorf("gates approved %v, %d tester runs", approved, r.ranAt(id, "t1"))
	}
}
