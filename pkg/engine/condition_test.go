package engine_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/graph"
)

// store makes raw the demo project's workflow the way a version saved before the newer rules stands there: written directly, past every check of a save.
func (r *rig) store(raw string) {
	r.t.Helper()
	g, err := graph.Parse([]byte(raw))
	if err != nil {
		r.t.Fatal(err)
	}
	var wid, vid int64
	if err := r.pool.QueryRow(r.ctx, `SELECT workflow_id FROM ao.projects WHERE slug='demo'`).Scan(&wid); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by) VALUES ($1,99,$2,$3,'stored',$4) RETURNING id`,
		wid, json.RawMessage(raw), g.SHA256, r.user).Scan(&vid); err != nil {
		r.t.Fatal(err)
	}
	r.exec(`UPDATE ao.workflows SET current_version_id=$2 WHERE id=$1`, wid, vid)
}

const implicitStages = `"schema": 1, "implicit": {"backlog": {"key": "backlog", "name": "Backlog", "owners": ["owner"]}, "blocked": {"key": "blocked", "name": "Blocked"}},`

// The condition stands straight after the stage: no save takes this any more, a stored version does.
const conditionAfterStage = `{` + implicitStages + ` "nodes": [
 {"id": "n1", "type": "trigger", "x": 1, "y": 1, "cfg": {"name": "Card placed", "kind": "owner_places"}},
 {"id": "n2", "type": "stage", "x": 1, "y": 1, "cfg": {"key": "build", "name": "Build", "icon": "build", "kind": "work", "owners": ["engineer"], "wip": true}},
 {"id": "n7", "type": "condition", "x": 1, "y": 1, "cfg": {"name": "QA result", "on": "verdict", "values": ["pass", "bug"]}},
 {"id": "n3", "type": "agent", "x": 1, "y": 1, "cfg": {"name": "Do the work", "agent": "engineer", "mode": "ro", "mcp": [], "retries": 1}},
 {"id": "n4", "type": "gate", "x": 1, "y": 1, "cfg": {"name": "Approve the work", "gate": "owner", "evidence": [{"kind": "report", "label": "Report", "required": false}]}},
 {"id": "n8", "type": "stage", "x": 1, "y": 1, "cfg": {"key": "done", "name": "Done", "icon": "done", "kind": "done", "owners": []}}],
"edges": [{"from": "n1", "to": "n2", "kind": "next"}, {"from": "n2", "to": "n7", "kind": "next"}, {"from": "n7", "to": "n4", "kind": "pass"}, {"from": "n7", "to": "n3", "kind": "bug"},
 {"from": "n3", "to": "n4", "kind": "next"}, {"from": "n4", "to": "n8", "kind": "next"}, {"from": "n4", "to": "n2", "kind": "back"}],
"moves": {"owner": [["backlog", "build"], ["build", "backlog"], ["build", "blocked"], ["blocked", "backlog"], ["blocked", "build"], ["done", "backlog"]]}}`

// Build (the engineer), QA (the tester), Verify (an owner gate and the condition that reads the tester).
const conditionBehindStage = `{` + implicitStages + ` "nodes": [
 {"id": "n1", "type": "trigger", "x": 1, "y": 1, "cfg": {"name": "Card placed", "kind": "owner_places"}},
 {"id": "n2", "type": "stage", "x": 1, "y": 1, "cfg": {"key": "build", "name": "Build", "icon": "build", "kind": "work", "owners": ["engineer"], "wip": true}},
 {"id": "n3", "type": "agent", "x": 1, "y": 1, "cfg": {"name": "Do the work", "agent": "engineer", "mode": "ro", "mcp": [], "retries": 1}},
 {"id": "n5", "type": "stage", "x": 1, "y": 1, "cfg": {"key": "qa", "name": "QA", "icon": "build", "kind": "work", "owners": ["engineer"], "wip": true}},
 {"id": "n6", "type": "agent", "x": 1, "y": 1, "cfg": {"name": "Check the result", "agent": "tester", "mode": "ro", "mcp": [], "retries": 1}},
 {"id": "n10", "type": "stage", "x": 1, "y": 1, "cfg": {"key": "verify", "name": "Verify", "icon": "build", "kind": "work", "owners": ["engineer"], "wip": true}},
 {"id": "n7", "type": "condition", "x": 1, "y": 1, "cfg": {"name": "QA result", "on": "verdict", "values": ["pass", "bug"]}},
 {"id": "n11", "type": "gate", "x": 1, "y": 1, "cfg": {"name": "Approve the release", "gate": "owner", "evidence": [{"kind": "report", "label": "Report", "required": false}]}},
 {"id": "n8", "type": "stage", "x": 1, "y": 1, "cfg": {"key": "done", "name": "Done", "icon": "build", "kind": "done", "owners": []}}],
"edges": [{"from": "n1", "to": "n2", "kind": "next"}, {"from": "n2", "to": "n3", "kind": "next"}, {"from": "n3", "to": "n5", "kind": "next"}, {"from": "n5", "to": "n6", "kind": "next"},
 {"from": "n6", "to": "n10", "kind": "next"}, {"from": "n10", "to": "n7", "kind": "next"}, {"from": "n7", "to": "n11", "kind": "pass"}, {"from": "n7", "to": "n2", "kind": "bug", "loop": true},
 {"from": "n11", "to": "n8", "kind": "next"}, {"from": "n11", "to": "n2", "kind": "back"}],
"moves": {"owner": [["backlog", "build"], ["build", "backlog"], ["build", "verify"], ["build", "blocked"], ["blocked", "backlog"], ["blocked", "build"], ["qa", "verify"], ["qa", "backlog"], ["verify", "backlog"]]}}`

func (r *rig) blockedAt(card int64, words ...string) {
	r.t.Helper()
	v := r.waitState(card, "blocked", 20*time.Second)
	for _, w := range words {
		if !strings.Contains(v.Detail, w) {
			r.t.Fatalf("blocked, but the words do not name %q: %+v", w, v)
		}
	}
}

// A card placed again has no result yet: what a step said in the earlier placement does not route it.
func TestAConditionIgnoresTheResultOfAnEarlierPlacement(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "placed again")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 20*time.Second)
	r.move(id, "backlog")
	r.store(conditionAfterStage)
	r.move(id, "build")
	r.blockedAt(id, "QA result", "Do the work")
}

// A card moved past its tester by hand stops: the engineer's pass is not the tester's.
func TestAConditionIgnoresTheResultOfAnotherStep(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.store(conditionBehindStage)
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		if s.Node == "n6" {
			return fakes.Behaviour{After: time.Hour}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: passed}
	}
	id := r.card("demo", "past the tester")
	r.move(id, "build")
	r.waitFor("the tester to run", 20*time.Second, func() bool { v := r.view(id); return v.Node == "n6" && v.State == "running" })
	if err := r.move(id, "verify"); err != nil {
		t.Fatal(err)
	}
	r.blockedAt(id, "QA result", "Check the result", "Move the card back")
}

// "Rounds exceeded", continue, resets the round counter: the condition still routes on the newest result of its step.
func TestAConditionReadsTheNewestResultAfterTheRoundsStartAgain(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.exec(`UPDATE ao.projects SET review_rounds=1 WHERE slug='demo'`)
	r.store(conditionBehindStage)
	var checks int
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		res := passed
		if s.Node == "n6" {
			if checks++; checks < 3 {
				res = `{"verdict":"bug","summary":"broken"}`
			}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: res}
	}
	id := r.card("demo", "rounds")
	r.move(id, "build")
	r.blockedAt(id, "needs a person")
	var item int64
	r.pool.QueryRow(r.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, id).Scan(&item)
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: id, Item: item, Option: "continue"}); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the release gate", 30*time.Second, func() bool { v := r.view(id); return v.Node == "n11" && v.State == "waiting_gate" })
}

// A version saved before the newer rules runs on: a step id a save refuses today does not stop its card.
func TestAStoredVersionThatBreaksANewerRuleStillRuns(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.store(strings.ReplaceAll(conditionBehindStage, `"n3"`, `"n 3"`))
	id := r.card("demo", "stored")
	r.move(id, "build")
	r.waitFor("the release gate", 30*time.Second, func() bool { v := r.view(id); return v.Node == "n11" && v.State == "waiting_gate" })
}
