package egress

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RefusalCap is how many refused requests are kept per run or build, and for a line of neither per UTC day; the count in egress_hosts keeps going.
const RefusalCap = 200

// FirstLook is how far back the first pass of a proxy with no cursor reads (in pieces of Chunk).
const FirstLook = 48 * time.Hour

// Chunk is the most of the log one podman call reads.
const Chunk = time.Hour

// Collector takes the proxy's access log into the database. The app runs it (cmd/ao/serve.go) as the user that owns the rootless podman of the proxy (ops/units/ao.service,
// User=ao_app; the launcher's own podman calls go the same way), so no new privilege is needed: Pod is the launcher's Step.Pod.
type Collector struct {
	DB    *pgxpool.Pool
	Pod   func(ctx context.Context, args ...string) (string, error)
	Squid string // the proxy's container (AO_SQUID)
	Base  string // first two octets of the run networks (AO_NET_BASE)
	Every time.Duration
}

// Run collects until ctx ends, every Every (default 30 s). A failed pass is recorded in words on the cursor row (the status page shows it).
func (c *Collector) Run(ctx context.Context) {
	every := c.Every
	if every == 0 {
		every = 30 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := c.Once(ctx); err != nil && ctx.Err() == nil {
			c.DB.Exec(ctx, `INSERT INTO ao.egress_cursor(squid, last_error) VALUES ($1,$2) ON CONFLICT (squid) DO UPDATE SET last_error=$2, updated_at=now()`, c.Squid, err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// settle is how old a piece of the log must be before the cursor may pass its end with no line in it: podman may still be writing lines of the last moments.
const settle = time.Minute

// Once reads the proxy's log from the cursor to now, in pieces of at most Chunk (the first pass reads FirstLook), each piece one podman call under its own timeout and one Ingest, so a
// long first pass makes progress and a failure keeps what was read. A proxy container with another id than at the last read was recreated: its old log is gone, and a gap row says
// from when to when nothing could be read.
func (c *Collector) Once(ctx context.Context) error {
	id, started, err := c.container(ctx)
	if err != nil {
		return err
	}
	ns, err := c.switchContainer(ctx, id, started)
	if err != nil {
		return err
	}
	now := time.Now()
	since := now.Add(-FirstLook)
	if ns > 0 {
		since = time.Unix(0, ns)
	}
	for since.Before(now) {
		until := minT(since.Add(Chunk), now)
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		out, err := c.Pod(pctx, "logs", "--timestamps", "--since", since.UTC().Format(time.RFC3339Nano), "--until", until.UTC().Format(time.RFC3339Nano), c.Squid)
		cancel()
		if err != nil {
			return fmt.Errorf("podman logs %s: %v: %s", c.Squid, err, firstLine(out))
		}
		var upto int64
		if now.Sub(until) > settle {
			upto = until.UnixNano()
		}
		if _, err := ingest(ctx, c.DB, c.Squid, c.Base, out, upto); err != nil {
			return err
		}
		since = until
	}
	return nil
}

// switchContainer records the container read from now on and returns the cursor. A container with another id than at the last read was recreated: its old log is gone, and a gap
// row (in the same transaction as the new id, so a failure leaves neither) says from when to when nothing could be read.
func (c *Collector) switchContainer(ctx context.Context, id string, started time.Time) (int64, error) {
	tx, err := c.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO ao.egress_cursor(squid) VALUES ($1) ON CONFLICT DO NOTHING`, c.Squid); err != nil {
		return 0, err
	}
	var ns int64
	var prev *string
	var readAt, window *time.Time
	if err := tx.QueryRow(ctx, `SELECT stamp_ns, container, read_at, (SELECT min(net_from) FROM ao.run_networks WHERE net_to IS NULL OR net_to >= $2) FROM ao.egress_cursor WHERE squid=$1 FOR UPDATE`,
		c.Squid, started.Add(-FirstLook)).Scan(&ns, &prev, &readAt, &window); err != nil {
		return 0, err
	}
	if prev != nil && *prev != id {
		if from, ok := GapFrom(ns, readAt, window, started); ok {
			if _, err := tx.Exec(ctx, `INSERT INTO ao.egress_gaps(squid, gap_from, gap_to) VALUES ($1,$2,$3)`, c.Squid, from, started); err != nil {
				return 0, err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.egress_cursor SET container=$2 WHERE squid=$1`, c.Squid, id); err != nil {
		return 0, err
	}
	return ns, tx.Commit(ctx)
}

// GapFrom is where the log a recreated proxy lost begins: after the cursor (the last line taken), or the last successful read when the cursor never moved. A log never read
// successfully has no such point: what was lost then is at most the runs' traffic, so the gap starts at the first run window the first pass would have covered (window, nil: none,
// and nothing of a run's was lost). ok false: no gap (it would end before it begins).
func GapFrom(ns int64, readAt, window *time.Time, started time.Time) (time.Time, bool) {
	var from *time.Time
	switch {
	case ns > 0:
		t := time.Unix(0, ns)
		from = &t
	case readAt != nil:
		from = readAt
	default:
		from = window
	}
	if from == nil || !from.Before(started) {
		return time.Time{}, false
	}
	return *from, true
}

// container is the proxy container's id and start time, as podman reports them.
func (c *Collector) container(ctx context.Context) (string, time.Time, error) {
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := c.Pod(pctx, "container", "inspect", "--format", `{{.Id}} {{.State.StartedAt.Format "2006-01-02T15:04:05.999999999Z07:00"}}`, c.Squid)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("podman container inspect %s: %v: %s", c.Squid, err, firstLine(out))
	}
	id, st, _ := strings.Cut(strings.TrimSpace(out), " ")
	if id == "" {
		return "", time.Time{}, fmt.Errorf("podman container inspect %s named no container", c.Squid)
	}
	started, err := time.Parse(time.RFC3339Nano, st)
	if err != nil {
		started = time.Now() // the start is unknown: a gap reaches until now
	}
	return id, started, nil
}

// Took is what one Ingest took in.
type Took struct{ Lines, Skipped, Old int }

// Ingest takes the text of `podman logs --timestamps` in: every line whose podman time is after the cursor, in one transaction with the cursor's move, so a line is counted once
// whatever restarts or repeats happen. The cursor row is locked for the transaction: two collectors cannot both count a line. A line the database will not take is skipped and
// counted (each line has its own savepoint), so one bad row never stalls the cursor. Every Ingest is a reading: read_at says when the log was last read, also when it was empty.
func Ingest(ctx context.Context, db *pgxpool.Pool, squid, base, text string) (Took, error) {
	return ingest(ctx, db, squid, base, text, 0)
}

// ingest is Ingest whose cursor moves at least to upto (the end of a settled piece of the log, read whole; 0: only as far as the last line).
func ingest(ctx context.Context, db *pgxpool.Pool, squid, base, text string, upto int64) (Took, error) {
	var took Took
	tx, err := db.Begin(ctx)
	if err != nil {
		return took, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO ao.egress_cursor(squid) VALUES ($1) ON CONFLICT DO NOTHING`, squid); err != nil {
		return took, err
	}
	var cur int64
	var untaken int
	if err := tx.QueryRow(ctx, `SELECT stamp_ns, untaken FROM ao.egress_cursor WHERE squid=$1 FOR UPDATE`, squid).Scan(&cur, &untaken); err != nil {
		return took, err
	}
	var lines []Line
	last := max(cur, upto)
	for _, raw := range strings.Split(text, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		lg, ok := SplitLogged(raw)
		if !ok {
			took.Skipped++
			continue
		}
		if lg.Stamp.UnixNano() <= cur {
			took.Old++
			continue
		}
		last = max(last, lg.Stamp.UnixNano())
		l, err := Parse(lg.Text)
		if err != nil {
			took.Skipped++
			continue
		}
		lines = append(lines, l)
	}
	var why *string
	if len(lines) > 0 {
		ws, err := windows(ctx, tx, lines)
		if err != nil {
			return took, err
		}
		for _, l := range lines {
			if _, err := tx.Exec(ctx, `SAVEPOINT line`); err != nil {
				return took, err
			}
			if err := storeLine(ctx, tx, Attribute(l, base, ws), l); err != nil {
				if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT line`); err != nil {
					return took, err
				}
				took.Skipped++
				w := fmt.Sprintf("a line of %s could not be stored: %s", l.At.Format(time.RFC3339), firstLine(err.Error()))
				why = &w
				continue
			}
			if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT line`); err != nil {
				return took, err
			}
			took.Lines++
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.egress_cursor SET stamp_ns=$2, lines=lines+$3, skipped=skipped+$4, untaken=$6, last_skip=coalesce($5, last_skip),
		read_at=now(), updated_at=now(), last_error=NULL WHERE squid=$1`, squid, last, took.Lines, took.Skipped, why, Untaken(untaken, took)); err != nil {
		return took, err
	}
	return took, tx.Commit(ctx)
}

// Untaken is how many lines were skipped since the last line taken, after a pass that took in t: a pass that takes a line ends a drift, any other pass (also a quiet one) keeps it.
func Untaken(prev int, t Took) int {
	if t.Lines > 0 {
		return 0
	}
	return prev + t.Skipped
}

// windows reads the networks that could have held an address of these lines (a window fits until Grace after its end).
func windows(ctx context.Context, tx pgx.Tx, lines []Line) ([]Window, error) {
	lo, hi := lines[0].At, lines[0].At
	for _, l := range lines {
		lo, hi = minT(lo, l.At), maxT(hi, l.At)
	}
	rows, err := tx.Query(ctx, `SELECT coalesce(run_id,0), coalesce(build_id,0), octet, net_from, net_to FROM ao.run_networks WHERE net_from < $2 AND (net_to IS NULL OR net_to >= $1)`, lo.Add(-Grace), hi.Add(time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ws []Window
	for rows.Next() {
		var w Window
		var to *time.Time
		if err := rows.Scan(&w.Run, &w.Build, &w.Octet, &w.From, &to); err != nil {
			return nil, err
		}
		if to != nil {
			w.To = *to
		}
		ws = append(ws, w)
	}
	return ws, rows.Err()
}

// storeLine adds one line to its owner's totals and, refused, keeps it: up to RefusalCap per run or build, and for neither (no window held the address) per UTC day, so one day's flood
// never hides the next day's.
func storeLine(ctx context.Context, tx pgx.Tx, o Owner, l Line) error {
	day := l.At.UTC().Truncate(24 * time.Hour)
	refused := 0
	var out, in *int64
	if l.BytesOut >= 0 {
		out, in = &l.BytesOut, &l.BytesIn
	}
	var forgotten bool // the run's words were deleted with its session: its refused addresses are not kept again. FOR SHARE waits for a delete under way.
	if l.Refused && o.Run != 0 {
		if err := tx.QueryRow(ctx, `SELECT log_deleted_at IS NOT NULL FROM ao.runs WHERE id=$1 FOR SHARE`, o.Run).Scan(&forgotten); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if l.Refused {
		refused = 1
	}
	if l.Refused && !forgotten {
		if _, err := tx.Exec(ctx, `INSERT INTO ao.egress_refusals(run_id, build_id, at, method, target, result) SELECT $1,$8,$2,$3,$4,$5
			WHERE (SELECT count(*) FROM ao.egress_refusals WHERE run_id=$1 AND build_id=$8 AND ($1<>0 OR $8<>0 OR (at >= $7 AND at < $7 + interval '1 day'))) < $6`,
			o.Run, l.At, l.Method, l.Target, fmt.Sprintf("%s/%d", l.Result, l.Status), RefusalCap, day, o.Build); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO ao.egress_hosts AS h (run_id, build_id, day, host, requests, refused, bytes_out, bytes_in, first_seen, last_seen) VALUES ($1,$8,$2,$3,1,$4,$5,$6,$7,$7)
		ON CONFLICT (run_id, build_id, day, host) DO UPDATE SET requests=h.requests+1, refused=h.refused+EXCLUDED.refused,
		  bytes_out=CASE WHEN EXCLUDED.bytes_out IS NULL THEN h.bytes_out ELSE coalesce(h.bytes_out,0)+EXCLUDED.bytes_out END,
		  bytes_in=CASE WHEN EXCLUDED.bytes_in IS NULL THEN h.bytes_in ELSE coalesce(h.bytes_in,0)+EXCLUDED.bytes_in END,
		  first_seen=least(h.first_seen, EXCLUDED.first_seen), last_seen=greatest(h.last_seen, EXCLUDED.last_seen)`,
		o.Run, day, l.Host, refused, out, in, l.At, o.Build)
	return err
}

func minT(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxT(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = cut.At(s, 200)
	}
	return s
}
