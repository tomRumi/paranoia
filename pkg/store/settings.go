package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/domain/config"
)

type settingsRepo struct{ q DBTX }

// Lookup reads the raw value of one setting; ok is false when no row holds it.
func (s settingsRepo) Lookup(ctx context.Context, name string) ([]byte, bool, error) {
	var raw []byte
	err := s.q.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key=$1`, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

// Get reads the setting k on q (a pool or a transaction) by config.Get's rule: a missing row is k's default, a wrong type an error.
func Get[T any](ctx context.Context, q DBTX, k config.Key[T]) (T, error) {
	return config.Get(ctx, settingsRepo{q: q}, k)
}

// ToolCallLimit is config.ToolCallLimit on q.
func ToolCallLimit(ctx context.Context, q DBTX) (time.Duration, error) {
	return config.ToolCallLimit(ctx, settingsRepo{q: q})
}
