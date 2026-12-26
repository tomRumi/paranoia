package engine_test

import (
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/store"
)

func (r *rig) key(card int64) (key string) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	return key
}

func (r *rig) close(card int64) {
	r.t.Helper()
	cards := &store.Cards{DB: r.pool}
	if err := cards.Close(r.ctx, r.key(card), "unwanted", "", "", contract.ActorID(r.user), "owner"); err != nil {
		r.t.Fatal(err)
	}
}

// PAR-41: a closed card is not moved or placed by anyone until it is reopened.
func TestAClosedCardIsNotMoved(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "closed")
	r.close(id)
	key := r.key(id)
	for _, to := range []string{"build", "qa", "blocked", "backlog"} {
		refusedWith(t, r.move(id, to), key+" is closed. Reopen it first.")
		refusedWith(t, r.deputy("move", id, to, "asked"), "is closed. Reopen it first.")
	}
	tx, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	refusedWith(t, r.eng.Place(r.ctx, tx, id, "build", contract.ActorID(r.user)), "is closed")
	tx.Rollback(r.ctx)
	if v := r.view(id); v.Stage != "backlog" || v.State != "idle" {
		t.Errorf("a refused move changed the closed card: %+v", v)
	}
	if _, err := (&store.Cards{DB: r.pool}).Reopen(r.ctx, key, contract.ActorID(r.user), "owner"); err != nil {
		t.Fatal(err)
	}
	if err := r.move(id, "build"); err != nil {
		t.Errorf("a reopened card does not start: %v", err)
	}
}

// A closed subtask is not placed when the parent passes its gate and does not keep the parent waiting; a parent with only closed subtasks does the work itself.
func TestAClosedSubtaskIsNeitherPlacedNorWaitedFor(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=50, max_agents=50`)
	// the demo workflow's Build stage, marked to wait for subtasks as the software workflows mark Refinement
	r.exec(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
		SELECT w.id, cur.version+1, jsonb_set(cur.graph::jsonb, '{nodes}', (SELECT jsonb_agg(CASE WHEN n->'cfg'->>'key'='build' THEN jsonb_set(n,'{cfg,waits_children}','true') ELSE n END) FROM jsonb_array_elements(cur.graph::jsonb->'nodes') n)), cur.graph_sha256, 'test waits for subtasks', cur.created_by
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE p.slug='demo' RETURNING id, workflow_id)
		UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`)
	child := func(parent int64, n int) int64 {
		id := r.card("demo", "subtask")
		r.exec(`UPDATE ao.cards SET parent_card_id=$2, child_position=$3 WHERE id=$1`, id, parent, n)
		return id
	}
	atGate := func(title string) int64 {
		id := r.card("demo", title)
		if err := r.move(id, "build"); err != nil {
			t.Fatal(err)
		}
		r.waitState(id, "waiting_gate", 15*time.Second)
		return id
	}
	parent := atGate("two subtasks, one closed")
	open, closed := child(parent, 1), child(parent, 2)
	r.close(closed)
	r.approve(parent)
	r.waitState(parent, "waiting_children", 15*time.Second)
	r.waitFor("the open subtask to be placed", 15*time.Second, func() bool { return r.view(open).Stage != "backlog" })
	if v := r.view(closed); v.Stage != "backlog" || v.State != "idle" {
		t.Errorf("the closed subtask was placed: %+v", v)
	}
	r.exec(`UPDATE ao.cards SET state='done', stage_key='done', due_at=NULL WHERE id=$1`, open)
	r.exec(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, parent) // a child reaching Done wakes its parent; this one was set by hand
	r.waitFor("the parent to stop waiting", 30*time.Second, func() bool { return r.view(parent).State != "waiting_children" })
	if v := r.view(parent); v.State == "blocked" {
		t.Errorf("the parent was blocked: %+v", v)
	}

	alone := atGate("its only subtask closed")
	only := child(alone, 1)
	r.close(only)
	r.approve(alone)
	r.waitFor("the parent to go on by itself", 15*time.Second, func() bool { v := r.view(alone); return v.Stage != "backlog" && v.State != "waiting_children" })
}
