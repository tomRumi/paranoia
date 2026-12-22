package engine_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// Rules that a mutant could switch off without a red test. Each test below names the mutant it kills.

func refused409(t *testing.T, what string, err error) {
	t.Helper()
	if rf, ok := err.(contract.Refusal); !ok || rf.Code != 409 {
		t.Errorf("%s: want a 409 refusal, got %v", what, err)
	}
}

// Mutants: placement not checked, round not checked, visit not checked. An answer carries the placement, the round and the visit of the gate the sender saw; a card
// that is somewhere else in time must refuse it, and nothing may change.
func TestAnAnswerFromAnOtherPlacementRoundOrVisitIsRefused(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "stale")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	var gateSeq int
	r.pool.QueryRow(r.ctx, `SELECT gate_seq FROM ao.cards WHERE id=$1`, id).Scan(&gateSeq)
	good := r.gate(id)
	good.Kind = "approve"
	cases := []struct {
		name string
		mut  func(c *contract.Command)
	}{
		{"placement of an earlier visit", func(c *contract.Command) { c.Placement = good.Placement + 1 }},
		{"a round the card is not in", func(c *contract.Command) { c.Round = 7 }},
		{"a visit the card is not in", func(c *contract.Command) { c.Visit = gateSeq + 5 }},
	}
	for _, tc := range cases {
		c := good
		c.ID = ""
		tc.mut(&c)
		_, err := r.cmd(c)
		refused409(t, tc.name, err)
		if v := r.view(id); v.State != "waiting_gate" {
			t.Errorf("%s moved the card: %+v", tc.name, v)
		}
		if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate'`, id); n != 0 {
			t.Errorf("%s left %d decisions", tc.name, n)
		}
	}
	c := good
	c.Visit = gateSeq // the exact visit still passes
	if _, err := r.cmd(c); err != nil {
		t.Fatalf("the current placement, round and visit must pass: %v", err)
	}
	r.waitState(id, "done", 10*time.Second)
}

// Mutant: the card's state is not checked. An approve names the gate node the card is at, but the card is not waiting there (here: it was Blocked by hand).
func TestAnApproveForAGateTheCardIsNotWaitingAtIsRefused(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "notwaiting")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	c := r.gate(id)
	c.Kind = "approve"
	r.cmd(contract.Command{Kind: "move", Card: id, ToStage: "blocked", Reason: "parked"}) // blocked by hand: a gate has no timer, so only the owner or a failure takes a card out of its wait
	r.waitState(id, "blocked", 10*time.Second)
	_, err := r.cmd(c) // the same node, placement and round: only the state differs
	refused409(t, "approve at a gate the card was blocked out of", err)
	if v := r.view(id); v.State != "blocked" {
		t.Fatalf("the approve moved a blocked card: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("an approve for a gate nobody waits at was recorded: %d", n)
	}
}

// Mutant: a dropped command is processed again. A command id whose refusal was recorded is answered with that refusal every time, even when the same words would
// pass now: the id is the sender's one question.
func TestARefusedCommandIdStaysRefused(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "dup")
	c := r.gate(id) // idle: no gate yet
	c.Kind, c.ID = "approve", "once-refused"
	_, err := r.cmd(c)
	refused409(t, "approve for a card that is in the Backlog", err)
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	c = r.gate(id)
	c.Kind, c.ID = "approve", "once-refused"
	_, err = r.cmd(c)
	refused409(t, "the same command id, now at the gate", err)
	if v := r.view(id); v.State != "waiting_gate" {
		t.Fatalf("a refused command id was applied the second time: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.commands WHERE id='once-refused' AND status='dropped'`); n != 1 {
		t.Fatalf("the refusal must stay recorded as dropped: %d", n)
	}
}

// Mutant: rerun works anywhere. Re-run belongs to a card that is Blocked at that step; a running card or another step is a 409 (design 4.9: "Move it back first").
func TestRerunOnlyOnTheBlockedStep(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "rerun")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	_, err := r.cmd(contract.Command{Kind: "rerun", Card: id})
	refused409(t, "rerun of a card that is running", err)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); n != 1 {
		t.Fatalf("a rerun of a running card started another run: %d runs", n)
	}
	if _, err := r.cmd(contract.Command{Kind: "cancel", Card: id}); err != nil {
		t.Fatal(err)
	}
	_, err = r.cmd(contract.Command{Kind: "rerun", Card: id, Node: "n99"})
	refused409(t, "rerun naming another step", err)
	if v := r.view(id); v.State != "blocked" {
		t.Fatalf("a rerun for another step moved the card: %+v", v)
	}
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id, Node: "n3"}); err != nil {
		t.Fatalf("rerun at the blocked step must work: %v", err)
	}
}

// Mutant: the agent verdict "fail" passes the gate. An agent gate (the reviewer runs, read only) sends the work back on send_back, bug and fail, and approves on
// approve and pass. The skeleton's gate is the owner's, so this builds a workflow whose gate is the reviewer's.
func TestAnAgentGateSendsBackOnFailAndApprovesOnPass(t *testing.T) {
	r := newRig(t, engine.Config{})
	raw, err := os.ReadFile("../../seed/graphs/skeleton.json")
	if err != nil {
		t.Fatal(err)
	}
	var g map[string]any
	json.Unmarshal(raw, &g)
	for _, n := range g["nodes"].([]any) {
		if n.(map[string]any)["id"] == "n4" {
			n.(map[string]any)["cfg"] = map[string]any{"name": "Reviewer's gate", "gate": "agent", "approver": "reviewer", "env": "build", "timeout_minutes": 5, "evidence": []any{}}
		}
	}
	graph, _ := json.Marshal(g)
	for _, q := range []string{
		`INSERT INTO ao.workflows(slug,name,kind) VALUES ('agentgate','agentgate','template')`,
	} {
		if _, err := r.pool.Exec(r.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,created_by) SELECT w.id,1,$1::jsonb,md5($1::text),(SELECT id FROM ao.actors WHERE name='system') FROM ao.workflows w WHERE w.slug='agentgate'`, string(graph)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.workflows w SET current_version_id=(SELECT id FROM ao.workflow_versions v WHERE v.workflow_id=w.id) WHERE w.slug='agentgate'`); err != nil {
		t.Fatal(err)
	}
	dbtest.Project(t, r.ctx, r.pool, "agentgate", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,wip_limit,max_agents,review_rounds,goals)
		SELECT 'agentgate','AGT','software',w.id,50,50,3,'agent gate' FROM ao.workflows w WHERE w.slug='agentgate' RETURNING id`)
	reviews := 0
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		v := "pass"
		if s.Agent == "reviewer" {
			reviews++
			if reviews == 1 {
				v = "fail"
			}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"` + v + `","summary":"review ` + v + `"}`}
	}
	id := r.card("agentgate", "agent gate")
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "done", 30*time.Second)
	if reviews != 2 {
		t.Fatalf("the reviewer ran %d times: a failed review must send the work back (once) and the second review passes", reviews)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='send_back' AND status='rejected'`, id); n != 1 {
		t.Fatalf("a failed review must be a rejected Decision: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='approve' AND status='decided'`, id); n != 1 {
		t.Fatalf("the passing review must be one approval: %d", n)
	}
	if v := r.view(id); !strings.Contains(v.Rounds, `"n4": 1`) {
		t.Fatalf("the send-back must count one round: %s", v.Rounds)
	}
}

// Mutant: a hand move that jumps inside the workflow leaves the old run alive. The run at the stage the card leaves is stopped, its slot freed and its container
// removed; the card then starts the entry of the stage it was moved to.
func TestAHandMoveStopsTheRunItLeaves(t *testing.T) {
	r := newRig(t, engine.Config{})
	sc := &script{slowQA: true}
	r.fl.Script = sc.fn
	id := r.card("demo", "leave")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	r.approve(id)
	r.waitState(id, "running", 10*time.Second)
	var old string
	r.pool.QueryRow(r.ctx, `SELECT container_name FROM ao.runs WHERE card_id=$1 AND node_id='n6' AND status='running'`, id).Scan(&old)
	if old == "" {
		t.Fatal("no QA run to leave")
	}
	if err := r.move(id, "build"); err != nil { // QA -> Build
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n6' AND status IN ('starting','running')`, id); n != 0 {
		t.Fatalf("the run at the stage the card left is still live: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n6' AND status='stopped' AND slot_pool IS NULL`, id); n != 1 {
		t.Fatalf("the left run must be stopped with its slot freed: %d", n)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gone := true
		for _, n := range r.fl.Names() {
			gone = gone && n != old
		}
		if gone {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the container %s of the left run is still there", old)
}
