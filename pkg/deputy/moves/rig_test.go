package moves_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The deputy-owner's own way to the engine, end to end: its gateway and its tools over the database and a running engine. These tests live here and not beside the engine's: the engine
// knows nothing of the deputy-owner's packages, and a change to one of them does not run the engine's tests.

type rig struct {
	t    *testing.T
	pool *pgxpool.Pool
	eng  engine.Engine
	ctx  context.Context
	user int64
}

// newRig: a migrated database, the generic seed (both demo projects) and the engine running over a fake launcher with fast timings.
func newRig(t *testing.T) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	// the seed leaves the system env on system.json's image; its digest comes from the record step once the box has built it
	var env, system int64
	if err := pool.QueryRow(ctx, `SELECT e.id, (SELECT id FROM ao.actors WHERE name='system') FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id
		JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.kind='system' AND ev.image_ref='localhost/ao-tools-review:2'`).Scan(&env, &system); err != nil {
		t.Fatalf("the system env after the seed: %v", err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	if _, err := store.NewEnvVersion(ctx, pool, env, system, store.EnvChange{Digest: &digest, Note: store.ReleaseImageNote}); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, ctx: ctx}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','test-owner') RETURNING id`).Scan(&r.user); err != nil {
		t.Fatal(err)
	}
	r.eng, err = engine.New(pool, engine.Deps{Launcher: fakes.New(), Evidence: evidence.Checker{}, Notify: store.Notifier{}}, engine.Config{Safety: 100 * time.Millisecond, RunPoll: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { r.eng.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done }) // runs before pool.Close (cleanups run last-in first-out)
	return r
}

func (r *rig) card(project, title string) int64 {
	r.t.Helper()
	var id int64
	err := r.pool.QueryRow(r.ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 RETURNING id, next_card_no-1 AS no)
		, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,$2,'backlog',$3 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, project, title, r.user).Scan(&id)
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

type view struct {
	State, Detail, Node, Stage, Tag string
	Rounds                          string
}

func (r *rig) view(card int64) view {
	var v view
	if err := r.pool.QueryRow(r.ctx, `SELECT state, state_detail, coalesce(engine_node,''), stage_key, coalesce(blocked_tag,''), rounds::text FROM ao.cards WHERE id=$1`, card).Scan(&v.State, &v.Detail, &v.Node, &v.Stage, &v.Tag, &v.Rounds); err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) count(sql string, a ...any) int {
	var n int
	if err := r.pool.QueryRow(r.ctx, sql, a...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// tick replaces the deputy-owner's row of a project's workflow, before the engine has read that version.
func (r *rig) tick(project string, moves ...[2]string) {
	r.t.Helper()
	if moves == nil {
		moves = [][2]string{}
	}
	row, _ := json.Marshal(moves)
	// a saved version is immutable: the ticks are a new version of the project's workflow
	r.exec(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
		SELECT w.id, cur.version+1, jsonb_set(cur.graph::jsonb, '{moves,deputy-owner}', $2::jsonb, true), cur.graph_sha256, 'test ticks', cur.created_by
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE p.slug=$1 RETURNING id, workflow_id)
		UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`, project, string(row))
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

// at puts a card at a position on its project's workflow without running anything.
func (r *rig) at(card int64, node, state, stage, blockedIn string) {
	r.t.Helper()
	r.exec(`UPDATE ao.cards c SET workflow_version_id=w.current_version_id, placement_seq=1, engine_node=$2, state=$3, stage_key=$4, blocked_from_stage=NULLIF($5,''), blocked_tag=CASE WHEN $3='blocked' THEN 'OWNER' END,
		due_at=now()+interval '1 day' FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=c.project_id AND c.id=$1`, card, node, state, stage, blockedIn)
}

func refusedWith(t *testing.T, err error, words ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("accepted, want a refusal saying %q", words)
		return
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refused with %q, which does not say %q", err, w)
		}
	}
}
