package engine

import (
	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/runlimit"
)

// A run the disk guard ended (pkg/diskguard, PAR-30): the guard stores why on the run before it stops the container, and that is the run's ending whatever else was seen.

// diskHit is the guard's reason on the run, nil when it has none.
func diskHit(tx Tx, run int64) *runlimit.Hit {
	var raw []byte
	tx.Q1(`SELECT limit_hit FROM ao.runs WHERE id=$1`, []any{run}, &raw)
	if h := runlimit.Parse(raw); h != nil && h.Disk {
		return h
	}
	return nil
}

func up(st contract.ContainerState) bool { return st.Exists && st.Status != "exited" }

// diskEnding is the exit table's first line: Blocked, never retried by itself. A live container is waited for, the guard is stopping it.
func diskEnding(s seen) outcome {
	st := s.st
	if up(st) {
		return outcome{then: thenPoll}
	}
	words := s.disk.DiskWords()
	why := words
	if s.tookBack != nil {
		why += " Not all of its work is in the project's repository: " + s.tookBack.Error()
	}
	return outcome{end: &ending{"failed", "INFRA", words}, exit: st.Exists, then: thenBlock, tag: "INFRA", why: why}
}

// diskStopped: the card's last run was ended for filling the disk and no person has taken the card up since. The deputy-owner leaves such a card alone: started again by
// itself it would fill the disk again.
func diskStopped(tx Tx, c *card) bool {
	var stopped bool
	err := tx.QueryRow(tx.ctx, `SELECT coalesce(r.limit_hit->>'disk' = 'true', false) AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=$1
			AND h.action IN ('card.moved','card.rerun','card.placed') AND h.at > r.ended_at AND coalesce(h.after->>'role','') <> $2)
		FROM ao.runs r WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 1`, c.ID, deputyRole).Scan(&stopped)
	if err == pgx.ErrNoRows {
		return false
	} else if err != nil {
		panic(err)
	}
	return stopped
}
