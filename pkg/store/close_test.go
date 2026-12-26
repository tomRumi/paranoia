package store_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-41: a Backlog card is closed with a reason and reopened into Keep for later; every refusal says why and changes nothing.
func TestCloseAndReopenABacklogCard(t *testing.T) {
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
	var keys []string
	for _, title := range []string{"one", "two", "three"} {
		key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: title, By: 1})
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	a, b, c := keys[0], keys[1], keys[2]
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (s string) {
		pool.QueryRow(ctx, `SELECT (SELECT string_agg(no||backlog_list||state||stage_key, ',' ORDER BY no) FROM ao.cards)||(SELECT count(*) FROM ao.history)`).Scan(&s)
		return
	}
	open := func() int {
		rows, err := store.ProjectList(ctx, pool)
		if err != nil || len(rows) != 1 {
			t.Fatalf("projects: %v %v", rows, err)
		}
		return rows[0].Open
	}
	refused := func(err error, words string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("want a refusal saying %q, got %v", words, err)
		}
	}
	before := state()
	refused(cards.Close(ctx, a, "", "", "", 1, "owner"), "Choose why")
	refused(cards.Close(ctx, a, "merged", "", "", 1, "owner"), "Name the card")
	refused(cards.Close(ctx, a, "merged", a, "", 1, "owner"), "into itself")
	refused(cards.Close(ctx, a, "merged", "P-999", "", 1, "owner"), "There is no card P-999")
	refused(cards.Close(ctx, a, "unwanted", "", strings.Repeat("é", store.MaxCloseNote+1), 1, "owner"), "longer than")
	refused(cards.Close(ctx, a, "unwanted", "", "", 1, ""), "may not change cards")
	_, err = cards.Reopen(ctx, a, 1, "owner")
	refused(err, "is not closed")
	if state() != before {
		t.Errorf("a refused close changed something: %s, was %s", state(), before)
	}
	exec(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title) SELECT 'q','question',id,1,'q?' FROM ao.cards WHERE title='one'`)
	refused(cards.Close(ctx, a, "unwanted", "", "", 1, "owner"), "open in the Inbox")
	exec(`UPDATE ao.inbox_items SET kind='notice'`)
	exec(`UPDATE ao.cards SET parent_card_id=(SELECT id FROM ao.cards WHERE title='three'), child_position=1 WHERE title='one'`)
	exec(`UPDATE ao.cards SET stage_key='build', state='waiting_children' WHERE title='three'`)
	refused(cards.Close(ctx, a, "unwanted", "", "", 1, "owner"), c+" is waiting for")
	refused(cards.Close(ctx, c, "unwanted", "", "", 1, "owner"), "waiting in the backlog")
	exec(`UPDATE ao.cards SET state='blocked', blocked_tag='OWNER' WHERE title='three'`)

	if n := open(); n != 3 {
		t.Fatalf("open cards before: %d", n)
	}
	if err := cards.Close(ctx, a, "merged", strings.ToLower(b), " in the new form ", 1, "owner"); err != nil {
		t.Fatal(err)
	}
	if n := open(); n != 2 {
		t.Errorf("open cards with one closed: %d, want 2", n)
	}
	var summary, who string
	pool.QueryRow(ctx, `SELECT h.summary, a.name FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='card.closed'`).Scan(&summary, &who)
	if summary != "closed the card: merged into "+b+". in the new form" || who == "" {
		t.Errorf("history: %q by %q", summary, who)
	}
	list, err := store.ClosedCards(ctx, pool, "p", "")
	if err != nil || len(list) != 1 || list[0].Key != a || list[0].Into != b || list[0].By != who || list[0].At.IsZero() {
		t.Fatalf("closed list: %+v %v", list, err)
	}
	refused(cards.Close(ctx, a, "unwanted", "", "", 1, "owner"), "closed already")
	refused(cards.SetList(ctx, a, "qualified", 1, "owner"), "Reopen it first")
	refused(cards.Close(ctx, b, "merged", a, "", 1, "owner"), "is closed itself")
	_, err = cards.Reopen(ctx, a, 1, "")
	refused(err, "may not change cards")
	// a closed card is never anywhere but idle in the Backlog, whatever writes it
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET state='ready' WHERE title='one'`); err == nil {
		t.Error("a closed card was made ready")
	}
	if _, err := cards.Reopen(ctx, a, 1, "owner"); err != nil {
		t.Fatal(err)
	}
	var back string
	pool.QueryRow(ctx, `SELECT backlog_list FROM ao.cards WHERE title='one'`).Scan(&back)
	if back != "later" || open() != 3 {
		t.Errorf("reopened into %q, open %d", back, open())
	}
	if n := 0; pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='card.reopened'`).Scan(&n) != nil || n != 1 {
		t.Errorf("reopen history rows: %d", n)
	}
	if list, _ := store.ClosedCards(ctx, pool, "p", ""); len(list) != 0 {
		t.Errorf("still listed: %+v", list)
	}
}

// A into B and B into A sent together must not both pass, or both cards leave the board.
func TestTwoCardsAreNotMergedIntoEachOther(t *testing.T) {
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
	card := func() string {
		key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "c", By: 1})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	for i := 0; i < 30; i++ {
		x, y := card(), card()
		res := make(chan error, 2)
		go func() { res <- cards.Close(ctx, x, "merged", y, "", 1, "owner") }()
		go func() { res <- cards.Close(ctx, y, "merged", x, "", 1, "owner") }()
		a, b := <-res, <-res
		if (a == nil) == (b == nil) {
			t.Fatalf("round %d: exactly one of the two merges passes, got %v and %v", i, a, b)
		}
		if refusal := errors.Join(a, b); !strings.Contains(refusal.Error(), "is closed itself") {
			t.Fatalf("round %d: the second is refused in words, got %v", i, refusal)
		}
	}
}

// The migration's down lines work with a closed card present and put it in Keep for later.
func TestTheDownLinesOfClosedCardsWorkWithAClosedCard(t *testing.T) {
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
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "p", Title: "c", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := cards.Close(ctx, key, "unwanted", "", "", 1, "owner"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../migrations/0760_closed_cards.sql")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if sql, ok := strings.CutPrefix(line, "-- down: "); ok {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
			ran++
		}
	}
	var list string
	var version int
	pool.QueryRow(ctx, `SELECT backlog_list, (SELECT count(*) FROM ao.schema_version WHERE version=760) FROM ao.cards`).Scan(&list, &version)
	if ran != 5 || list != "later" || version != 0 {
		t.Errorf("ran %d down lines: the card is in %q, version rows %d", ran, list, version)
	}
}
