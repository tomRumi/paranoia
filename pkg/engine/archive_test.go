package engine_test

import (
	"testing"
	"time"

	"agent_orchestrator/pkg/engine"
)

// An archived project moves nothing (provision.Archive): the engine claims none of its cards, so no run starts; unarchived, the same card goes on from where it stood.
func TestAnArchivedProjectsCardIsNeverClaimed(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "archived")
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET archived_at=now() WHERE slug='demo'`)
	r.move(id, "build")
	r.pool.Exec(r.ctx, `UPDATE ao.cards SET due_at=now() WHERE id=$1`, id)
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		if v := r.view(id); v.State == "waiting_gate" || v.State == "running" || r.fl.TotalStarts() != 0 {
			t.Fatalf("the card of an archived project went on: %+v, %d starts", v, r.fl.TotalStarts())
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET archived_at=NULL WHERE slug='demo'`)
	r.waitState(id, "waiting_gate", 15*time.Second)
}
