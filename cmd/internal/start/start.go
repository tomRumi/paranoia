// Package start holds what the commands share at start: an env value with a default and the database pool, tried until it answers. cmd/ao and cmd/ao-broker both use it, so the
// broker's binary needs nothing of cmd/ao.
package start

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/store"
)

// EnvOr is the environment value of k, or d when it is empty.
func EnvOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// OpenWithRetry opens the pool, trying every second for up to total (the database may start after the command). Nil when it never answered; the last error is printed.
func OpenWithRetry(ctx context.Context, dsn string, total time.Duration) *pgxpool.Pool {
	deadline := time.Now().Add(total)
	for {
		p, err := store.Open(ctx, dsn)
		if err == nil {
			return p
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "database: last error:", err)
			return nil
		}
		time.Sleep(time.Second)
	}
}
