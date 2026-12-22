package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Listen calls wake whenever a NOTIFY arrives on channel, until ctx ends. It takes a connection of its own and takes a new one when that breaks. The one place that listens:
// the broker (grants), the evidence importer and anything else that must not wait for a poll.
func Listen(ctx context.Context, pool *pgxpool.Pool, channel string, wake func()) {
	for ctx.Err() == nil {
		listenOnce(ctx, pool, channel, wake)
	}
}

func listenOnce(ctx context.Context, pool *pgxpool.Pool, channel string, wake func()) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		time.Sleep(time.Second)
		return
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `LISTEN `+channel); err != nil {
		time.Sleep(time.Second)
		return
	}
	for ctx.Err() == nil {
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := conn.Conn().WaitForNotification(wctx)
		cancel()
		if err == nil {
			wake()
		} else if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return // the connection broke: take a new one
		}
	}
}
