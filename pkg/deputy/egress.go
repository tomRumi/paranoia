package deputy

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Observer is the egress proxy's record (pkg/egress's proxy log; EgressObserver reads it). Squid logs an HTTPS CONNECT when its tunnel
// closes and the collector reads the log every 30 s, so a run's requests are known only after the run has ended and a collector pass has read past its network window plus the grace.
type Observer interface {
	// Covered says whether the proxy log has been read past the end of the run's network window plus its grace: only then does Observed tell the whole truth about the run.
	Covered(ctx context.Context, runID int64) (bool, error)
	// Observed says whether the proxy let a request from the run to the host through (requests > refused).
	Observed(ctx context.Context, runID int64, host string) (bool, error)
}

// EgressObserver is the Observer on the proxy record (migration 0150: ao.egress_cursor, ao.run_networks, ao.egress_hosts).
type EgressObserver struct{ DB *pgxpool.Pool }

// EgressGrace is pkg/egress Grace (60 s: squid logs a CONNECT when its tunnel closes, which can be after the run's network was removed) plus 30 s for podman's writing.
const EgressGrace = 90 * time.Second

// Covered: every proxy's log was last read (read_at) after the end of the run's last network window (its run's end where the window's end was never recorded) plus EgressGrace.
func (o EgressObserver) Covered(ctx context.Context, runID int64) (bool, error) {
	var ok bool
	err := o.DB.QueryRow(ctx, `SELECT coalesce((SELECT min(read_at) FROM ao.egress_cursor) >= coalesce((SELECT max(coalesce(n.net_to, r.ended_at)) FROM ao.run_networks n WHERE n.run_id=r.id), r.ended_at)
		+ make_interval(secs => $2), false) FROM ao.runs r WHERE r.id=$1 AND r.ended_at IS NOT NULL`, runID, EgressGrace.Seconds()).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// Observed: the proxy let at least one request of the run to the host through (requests > refused, over every day of the run).
func (o EgressObserver) Observed(ctx context.Context, runID int64, host string) (bool, error) {
	var ok bool
	err := o.DB.QueryRow(ctx, `SELECT coalesce(sum(requests) > sum(refused), false) FROM ao.egress_hosts WHERE run_id=$1 AND lower(host)=lower($2)`, runID, host).Scan(&ok)
	return ok, err
}
