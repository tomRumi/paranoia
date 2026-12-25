package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Listen calls wake whenever a NOTIFY arrives on channel, until ctx ends. It keeps a connection of its own, outside the pool, and takes a new one when that breaks: a listener that
// held one of the pool's left nothing for the queries on a small server, where the pool is 4 (five listeners, 2.3.0's first install on two cores). The one place that listens: the
// engine, the broker (grants), the evidence importer and anything else that must not wait for a poll.
func Listen(ctx context.Context, pool *pgxpool.Pool, channel string, wake func()) {
	for ctx.Err() == nil {
		listenOnce(ctx, pool, channel, wake)
	}
}

func listenOnce(ctx context.Context, pool *pgxpool.Pool, channel string, wake func()) {
	pc, err := pool.Acquire(ctx)
	if err != nil {
		time.Sleep(time.Second)
		return
	}
	conn := pc.Hijack() // the pool may open another in its place
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn.Close(cctx)
		cancel()
	}()
	if _, err := conn.Exec(ctx, `LISTEN `+channel); err != nil {
		time.Sleep(time.Second)
		return
	}
	for ctx.Err() == nil {
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := conn.WaitForNotification(wctx)
		cancel()
		if err == nil {
			wake()
		} else if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return // the connection broke: take a new one
		}
	}
}
