package runs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The deputy-owner that runs a project, over a database and a running engine. These tests live here and not beside the engine's: the engine knows nothing of the deputy-owner's packages,
// and a change to one of them, or to a settings page they use, does not run the engine's tests (ci/gates/merge-gates-selftest.sh, selection (a)).

type view struct {
	State, Detail, Node, Stage, Tag string
	Rounds                          string
}

type rig struct {
	t    *testing.T
	pool *pgxpool.Pool
	eng  engine.Engine
	fl   *fakes.Launcher
	ctx  context.Context
	user int64
}

// newRig: a migrated database, the generic seed (both demo projects), a fake launcher, the engine running with fast timings.
func newRig(t *testing.T, cfg engine.Config, with ...func(*engine.Deps)) *rig {
	t.Helper()
	dsn := dbtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, ctx: ctx, fl: fakes.New()}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','test-owner') RETURNING id`).Scan(&r.user); err != nil {
		t.Fatal(err)
	}
	if cfg.Safety == 0 {
		cfg.Safety = 100 * time.Millisecond
	}
	if cfg.RunPoll == 0 {
		cfg.RunPoll = 100 * time.Millisecond
	}
	deps := engine.Deps{Launcher: r.fl, Evidence: evidence.Checker{}, Notify: store.Notifier{}}
	for _, f := range with {
		f(&deps)
	}
	r.eng, err = engine.New(pool, deps, cfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { r.eng.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done }) // runs before pool.Close (cleanups run last-in first-out)
	return r
}

func (r *rig) view(card int64) view {
	var v view
	if err := r.pool.QueryRow(r.ctx, `SELECT state, state_detail, coalesce(engine_node,''), stage_key, coalesce(blocked_tag,''), rounds::text FROM ao.cards WHERE id=$1`, card).Scan(&v.State, &v.Detail, &v.Node, &v.Stage, &v.Tag, &v.Rounds); err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) close(card int64) {
	r.t.Helper()
	if err := (&store.Cards{DB: r.pool}).Close(r.ctx, r.keys(card)[0], "unwanted", "", "", contract.ActorID(r.user), "owner"); err != nil {
		r.t.Fatal(err)
	}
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

func (r *rig) cmd(c contract.Command) (contract.Result, error) {
	if c.ID == "" {
		c.ID = fmt.Sprintf("t-%d", time.Now().UnixNano())
	}
	c.By, c.Role, c.Decider = contract.ActorID(r.user), "owner", true
	if c.Round == 0 {
		c.Round = -1
	}
	return engine.Apply(r.ctx, r.eng, r.pool, c)
}

func (r *rig) move(card int64, to string) error {
	_, err := r.cmd(contract.Command{Kind: "move", Card: card, ToStage: to})
	return err
}

// waitFor: a wait on an event (a hook that fired, a container gone, a count reached) with a deadline; the test fails with what it waited for. A fixed sleep and one look at the state was a race on a loaded box.
func (r *rig) waitFor(what string, d time.Duration, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("waited %s for %s", d, what)
		}
	}
}

func (r *rig) waitState(card int64, want string, d time.Duration) view {
	r.t.Helper()
	end := time.Now().Add(d)
	var v view
	for time.Now().Before(end) {
		if v = r.view(card); v.State == want {
			return v
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("card %d: wanted state %s within %s, it is %+v", card, want, d, v)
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

// runRig: the demo project's workflow ticks what the deputy-owner needs, its Build limit is `limit`, and order puts cards into the owner's order.
func runRig(t *testing.T, limit int) *rig {
	t.Helper()
	r := newRig(t, engine.Config{})
	r.tick("demo", [2]string{"backlog", "build"}, [2]string{"blocked", "build"}, [2]string{"blocked", "backlog"}, [2]string{"build", "blocked"}, [2]string{"build", "backlog"})
	r.exec(`UPDATE ao.projects SET wip_limit=$1 WHERE slug='demo'`, limit)
	return r
}

func (r *rig) order(cards ...int64) {
	r.t.Helper()
	for i, c := range cards {
		r.exec(`UPDATE ao.cards SET run_position=$2 WHERE id=$1`, c, i+1)
	}
}

func (r *rig) question(card int64, neverAlone string) (item int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,never_alone) VALUES ('q:'||$1::bigint,'question',$1::bigint,$2,'which colour?','',$3) RETURNING id`, card, r.user, neverAlone).Scan(&item); err != nil {
		r.t.Fatal(err)
	}
	return item
}
