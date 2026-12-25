package store_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// BacklogProject names the project of a card that waits in the Backlog, and refuses one that is in a stage, running or missing: the rule the deputy-owner's triage is held to.
func TestBacklogProjectOnlyNamesACardWaitingInTheBacklog(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	cards := &store.Cards{DB: pool, Files: t.TempDir()}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	if slug, err := cards.BacklogProject(ctx, key); err != nil || slug != "p" {
		t.Fatalf("a backlog card: %q %v", slug, err)
	}
	for _, bad := range []string{"P-999", "nodash", "Q-1"} {
		if _, err := cards.BacklogProject(ctx, bad); err == nil {
			t.Errorf("%s: a card that does not exist was named", bad)
		}
	}
	for _, move := range []string{`UPDATE ao.cards SET stage_key='build'`, `UPDATE ao.cards SET state='running'`} {
		pool.Exec(ctx, `UPDATE ao.cards SET stage_key='backlog', state='idle'`)
		if _, err := pool.Exec(ctx, move); err != nil {
			t.Fatalf("%s: %v", move, err)
		}
		if slug, err := cards.BacklogProject(ctx, key); err == nil {
			t.Errorf("%s: the card was named (%q) though it is not waiting in the backlog", move, slug)
		}
	}
}

// The Backlog-only rule of the deputy-owner's triage holds in the store, in the same transaction as the write: a card that left the Backlog between the policy's look and the write (or
// a caller that never asked the policy) is refused and nothing changes. The owner's own Edit and SetPriority on the card page still work in any stage.
func TestTheBacklogWritesRefuseACardInAStageAtTheWrite(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	cards := &store.Cards{DB: pool, Files: t.TempDir()}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	// in the Backlog all three work
	if err := cards.EditBacklog(ctx, key, ptr("new title"), ptr("notes"), nil, 1); err != nil {
		t.Fatalf("edit in the backlog: %v", err)
	}
	if err := cards.SetPriorityBacklog(ctx, key, "high", 1); err != nil {
		t.Fatalf("rank in the backlog: %v", err)
	}
	if err := cards.SetList(ctx, key, "later", 1, "owner"); err != nil {
		t.Fatalf("move in the backlog: %v", err)
	}
	for _, move := range []string{`UPDATE ao.cards SET stage_key='build'`, `UPDATE ao.cards SET state='running'`} {
		pool.Exec(ctx, `UPDATE ao.cards SET stage_key='backlog', state='idle', title='new title', priority='high', backlog_list='later'`)
		if _, err := pool.Exec(ctx, move); err != nil {
			t.Fatal(err)
		}
		if err := cards.EditBacklog(ctx, key, ptr("other"), ptr("x"), nil, 1); err == nil {
			t.Errorf("%s: EditBacklog wrote a card outside the backlog", move)
		}
		if err := cards.SetPriorityBacklog(ctx, key, "low", 1); err == nil {
			t.Errorf("%s: SetPriorityBacklog wrote a card outside the backlog", move)
		}
		if err := cards.SetList(ctx, key, "qualified", 1, "owner"); err == nil {
			t.Errorf("%s: SetList moved a card outside the backlog", move)
		}
		var title, prio, list string
		pool.QueryRow(ctx, `SELECT title, priority, coalesce(backlog_list,'') FROM ao.cards`).Scan(&title, &prio, &list)
		if title != "new title" || prio != "high" || list != "later" {
			t.Errorf("%s: a refused write changed the card: %q %q %q", move, title, prio, list)
		}
	}
	// the owner's card page is not held to the Backlog
	pool.Exec(ctx, `UPDATE ao.cards SET stage_key='build', state='idle'`)
	if err := cards.Edit(ctx, key, "owner edit", "n", nil, 1); err != nil {
		t.Errorf("the owner's edit of a card in a stage: %v", err)
	}
	if err := cards.SetPriority(ctx, key, "low", 1); err != nil {
		t.Errorf("the owner's rank of a card in a stage: %v", err)
	}
}
