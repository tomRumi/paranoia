package chat

import (
	"context"

	"agent_orchestrator/pkg/runlimit"
)

// diskEnd is how a run that is about to end counts: one the disk guard ended (PAR-30) is failed with that reason, whatever its container or anything else then said.
func (r *Runner) diskEnd(ctx context.Context, runID int64, status, reason string) (string, string) {
	var raw []byte
	r.DB.QueryRow(context.WithoutCancel(ctx), `SELECT limit_hit FROM ao.runs WHERE id=$1`, runID).Scan(&raw) // not read: the run ends as it was said
	if h := runlimit.Parse(raw); h != nil && h.Disk {
		return "failed", h.DiskWords()
	}
	return status, reason
}

// sweepDisk ends the left-over runs the disk guard had ended with its reason, before the others end as lost.
func (r *Runner) sweepDisk(ctx context.Context, ids []int64, alive []string) error {
	for _, id := range ids {
		status, reason := r.diskEnd(ctx, id, "", "")
		if status == "" {
			continue
		}
		if _, err := r.DB.Exec(ctx, `UPDATE ao.runs SET status=$2, reason=$3, ended_at=now() WHERE id=$1 AND status IN ('starting','running') AND NOT (container_name = ANY($4))`,
			id, status, reason, alive); err != nil {
			return err
		}
	}
	return nil
}
