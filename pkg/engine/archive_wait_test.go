package engine

import (
	"context"
	"testing"
	"time"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A1.3: the card of an archived project is nobody's work, so it is not a reason to wake (the loop would spin at 20 Hz on a ready card that claim never takes) and it is not overdue
// in Health. Claim, the wait and Health share one predicate (movable).
func TestAnArchivedProjectsCardNeitherWakesTheLoopNorIsOverdue(t *testing.T) {
	dbtest.Parallel(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, wf, proj int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','u') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	proj = dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,state,due_at) VALUES ($1,1,'ready','build',$2,'ready',now()-interval '1 hour')`, proj, actor); err != nil {
		t.Fatal(err)
	}
	en, err := New(pool, Deps{Notify: store.Notifier{}}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	e := en.(*eng)
	if w := e.sleepSeconds(ctx); w > 0.06 {
		t.Fatalf("a ready card is overdue and the loop has to wake for it at once, but sleeps %.2f s", w)
	}
	if h := e.Health(ctx); h.MaxOverdueSecs < 3000 {
		t.Fatalf("the ready card is an hour overdue, health says %.0f s", h.MaxOverdueSecs)
	}
	pool.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, proj)
	if w := e.sleepSeconds(ctx); w < e.cfg.Safety.Seconds()-time.Second.Seconds()*0.001 {
		t.Fatalf("the card of an archived project wakes the loop: sleep %.2f s, want the safety interval %.2f s", w, e.cfg.Safety.Seconds())
	}
	if h := e.Health(ctx); h.MaxOverdueSecs != 0 {
		t.Fatalf("the card of an archived project is overdue in health: %.0f s", h.MaxOverdueSecs)
	}
}
