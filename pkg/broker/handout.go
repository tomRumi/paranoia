package broker

import (
	"context"
	"fmt"
)

// recordHandout is the ONE way the broker audits a secret that leaves the vault: the history row (the name and where it went, never the value). It returns an error when the row cannot be
// written, and every caller then hands out NOTHING ("not audited: not handed out"): a hand-out with no record is the one thing the history exists to rule out. run is the run the value is
// for, or 0 for a hand-out that belongs to no run (a connector, a code host, a provider module, a skill source). Call it after the read and before the value is returned.
func (b *Broker) recordHandout(ctx context.Context, actor, run int64, summary string) error {
	if _, err := b.Pool.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, run_id, summary) VALUES ($1,'secret','secret.used',NULLIF($2,0),$3)`, actor, run, summary); err != nil {
		return fmt.Errorf("the hand-out cannot be recorded, so nothing was handed out: %v", shorten(err))
	}
	return nil
}

// systemActor is the actor of a hand-out that no person and no run asked for. A broker that cannot find it cannot audit, so the hand-out is refused like any other unrecorded one.
func (b *Broker) systemActor(ctx context.Context) (int64, error) {
	var actor int64
	if err := b.Pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1`).Scan(&actor); err != nil {
		return 0, fmt.Errorf("the hand-out cannot be recorded (no system actor), so nothing was handed out: %v", shorten(err))
	}
	return actor, nil
}

// noteUse audits a secret the broker itself uses on the host (an SSH key, a refresh token), as recordHandout does for one it hands out: the name and what for, never the value, with the run it
// was for (0: none), and the credential's "last used". An error means the use is not recorded, and the caller does not go on with it.
func (b *Broker) noteUse(ctx context.Context, ref *SecretRef, run int64, what string) error {
	if b.Pool == nil {
		return nil
	}
	actor, err := b.systemActor(ctx)
	if err != nil {
		return err
	}
	if _, err := b.Pool.Exec(ctx, `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, ref.Name, "the broker ("+what+")"); err != nil {
		return fmt.Errorf("the use of %s cannot be recorded, so it was not made: %v", ref.Name, shorten(err))
	}
	return b.recordHandout(ctx, actor, run, "secret "+ref.Name+" used by the broker: "+what)
}
