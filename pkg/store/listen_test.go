package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The pool of a server with up to four cores has four connections. Listeners that kept theirs from it left none for the queries: the app started and answered nothing.
func TestListenersLeaveThePoolToTheQueries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	defer cancel()
	woken := make(chan string, 100)
	for _, ch := range []string{"one", "two", "three"} {
		go store.Listen(ctx, pool, ch, func() { woken <- ch })
	}
	got := map[string]bool{}
	for deadline := time.Now().Add(20 * time.Second); len(got) < 3; {
		if time.Now().After(deadline) {
			t.Fatalf("only %v were woken", got)
		}
		qctx, done := context.WithTimeout(ctx, 3*time.Second)
		_, err := pool.Exec(qctx, `SELECT pg_notify(c, '') FROM unnest(ARRAY['one','two','three']) c`)
		done()
		if err != nil {
			t.Fatalf("a query found no connection beside the listeners: %v", err)
		}
		select {
		case ch := <-woken:
			got[ch] = true
		case <-time.After(100 * time.Millisecond):
		}
	}
}
