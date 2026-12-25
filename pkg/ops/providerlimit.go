package ops

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/hold"
)

// ProviderLimitName is the cause of the notice that a model's limit is reached.
const ProviderLimitName = "provider_limit"

// ProviderLimits keeps one alert per held provider (pkg/hold), however many cards wait for it. It is no Cause of the Watch: the alert's words and push time change while it is open,
// and it ends at once with the hold. The phone is told only of a wait longer than an hour.
type ProviderLimits struct {
	Store Store
	Log   *log.Logger
}

// Run looks at once, then every 30 s, until ctx ends.
func (p ProviderLimits) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if err := p.Once(ctx, time.Now()); err != nil && ctx.Err() == nil {
			p.Log.Printf("ops: the providers' limits: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once raises, updates and resolves the alerts to match the holds at now.
func (p ProviderLimits) Once(ctx context.Context, now time.Time) error {
	rows, err := p.Store.DB.Query(ctx, `SELECT id FROM ao.providers WHERE hold_since IS NOT NULL`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	open := []string{}
	for _, id := range ids {
		s, err := hold.Get(ctx, p.Store.DB, id)
		if err != nil {
			return err
		}
		if !s.Active(now) {
			continue
		}
		key := fmt.Sprintf("provider.limit:%d", id)
		if err := p.Store.RaiseAt(ctx, key, s.Words(now)+". Its cards wait and go on by themselves.", ProviderLimitName, pushAt(s, now)); err != nil {
			return err
		}
		open = append(open, key)
	}
	rows, err = p.Store.DB.Query(ctx, `SELECT key FROM ao.alerts WHERE cause=$1 AND resolved_at IS NULL AND key <> ALL($2::text[])`, ProviderLimitName, open)
	if err != nil {
		return err
	}
	over, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, key := range over {
		if err := p.Store.Resolve(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// pushAt is when the phone may hear of s: at once for a named wait of more than an hour. A shorter one is over, and its alert resolved, before the time returned; a wait without a
// time is told when it has lasted an hour.
func pushAt(s hold.State, now time.Time) time.Time {
	switch {
	case !s.Timed:
		return s.Since.Add(time.Hour)
	case s.Until.Sub(s.Since) > time.Hour:
		return now
	}
	return s.Until.Add(time.Hour)
}
