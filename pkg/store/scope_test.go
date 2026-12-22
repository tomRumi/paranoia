package store_test

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Every write to the scope keeps the previous text: an owner save that changes it adds a history row (before = the old text, after = the new, actor = the saver); one that leaves it as it was adds none,
// and a save that sends no scope leaves it alone.
func TestAnEditThatChangesTheScopeKeepsThePreviousText(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner-x') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	cards := &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	edit := func(scope *string) {
		t.Helper()
		if err := cards.Edit(ctx, key, "t", "notes", scope, contract.ActorID(actor)); err != nil {
			t.Fatal(err)
		}
	}
	rows := func() (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='card.scope_edited'`).Scan(&n)
		return
	}
	one, two := "A1: first", "A1: second"
	edit(&one)
	if rows() != 1 {
		t.Fatalf("setting the scope adds one row, got %d", rows())
	}
	edit(&two)
	var before, after string
	var by int64
	pool.QueryRow(ctx, `SELECT before->>'scope_md', after->>'scope_md', actor_id FROM ao.history WHERE action='card.scope_edited' ORDER BY id DESC LIMIT 1`).Scan(&before, &after, &by)
	if before != one || after != two || by != actor {
		t.Errorf("the row must keep the previous text and name the saver: before=%q after=%q by=%d", before, after, by)
	}
	edit(&two)
	edit(nil)
	if rows() != 2 {
		t.Errorf("an unchanged save adds no row, got %d", rows())
	}
	var now string
	pool.QueryRow(ctx, `SELECT coalesce(scope_md,'') FROM ao.cards c WHERE title='t'`).Scan(&now)
	if now != two {
		t.Errorf("a save without a scope field must leave the scope: %q", now)
	}
}

// Review follow-ups. A scope-only save is not an edit of the title or notes; the owner's scope is capped at the broker's limit, refused in words; and a save that sends no scope (the owner changed
// only the title) leaves what an agent wrote after the page was loaded.
func TestScopeSavesAreCappedQuietAboutNotesAndNeverStale(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var wf, actor int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner-y') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	cards := &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", Body: "n", By: contract.ActorID(actor)})
	if err != nil {
		t.Fatal(err)
	}
	count := func(action string) (n int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action=$1`, action).Scan(&n)
		return
	}
	s := "A1: x"
	if err := cards.Edit(ctx, key, "t", "n", &s, contract.ActorID(actor)); err != nil {
		t.Fatal(err)
	}
	if count("card.scope_edited") != 1 || count("card.edited") != 0 {
		t.Errorf("a scope-only save adds the scope row and no title-or-notes row: scope=%d edited=%d", count("card.scope_edited"), count("card.edited"))
	}
	long := strings.Repeat("x", 20001)
	if err := cards.Edit(ctx, key, "t", "n", &long, contract.ActorID(actor)); err == nil || !strings.Contains(err.Error(), "20000") {
		t.Errorf("a scope over the limit is refused in words naming the limit: %v", err)
	}
	// the page was loaded with "A1: x"; an agent writes a new scope; the owner then saves only a new title
	pool.Exec(ctx, `UPDATE ao.cards SET scope_md='A1: agent wrote this'`)
	if err := cards.Edit(ctx, key, "new title", "n", nil, contract.ActorID(actor)); err != nil {
		t.Fatal(err)
	}
	var now string
	pool.QueryRow(ctx, `SELECT scope_md FROM ao.cards`).Scan(&now)
	if now != "A1: agent wrote this" || count("card.edited") != 1 {
		t.Errorf("a title-only save keeps the agent's scope and adds one edited row: %q edited=%d", now, count("card.edited"))
	}
}
