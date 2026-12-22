package health

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The state of the proxy's log reading (pkg/egress's cursor row): one rule, read by the egress tile, the status page's Proxy log box and the run page, so they never disagree.

type proxyLog struct {
	Dot, Text      string // "" read lately; "b" never read, failed or stale; "n" no proxy configured
	ReadAt         *time.Time
	Lines, Skipped int64
	Untaken        int // lines skipped since the last line taken
	LastSkip       string
}

// staleAfter is how old the last read may be before it is no reading: the collector reads every 30 s.
const staleAfter = 3 * time.Minute

func (h *H) proxyLog(ctx context.Context) proxyLog {
	if h.Squid == "" {
		return proxyLog{Dot: "n", Text: "Proxy not configured: this instance has no walled launcher, so no proxy log is read."}
	}
	var p proxyLog
	var lastErr, skip *string
	err := h.DB.QueryRow(ctx, `SELECT read_at, last_error, lines, skipped, untaken, last_skip FROM ao.egress_cursor WHERE squid=$1`, h.Squid).
		Scan(&p.ReadAt, &lastErr, &p.Lines, &p.Skipped, &p.Untaken, &skip)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return proxyLog{Dot: "b", Text: "The proxy's log state cannot be read: " + oneLine(err.Error())}
	}
	if skip != nil {
		p.LastSkip = *skip
	}
	switch {
	case p.ReadAt == nil && lastErr != nil:
		p.Dot, p.Text = "b", "The proxy's log has never been read: the last try failed ("+oneLine(*lastErr)+")."
	case p.ReadAt == nil:
		p.Dot, p.Text = "b", "The proxy's log has never been read on this instance: an empty table says nothing."
	case lastErr != nil:
		p.Dot, p.Text = "b", "The last read of the proxy's log failed ("+oneLine(*lastErr)+"); the last good read was "+h.clock(*p.ReadAt)+"."
	case time.Since(*p.ReadAt) > staleAfter:
		p.Dot, p.Text = "b", "The proxy's log was last read "+h.clock(*p.ReadAt)+", "+time.Since(*p.ReadAt).Round(time.Second).String()+" ago."
	default:
		p.Text = "Proxy log read " + h.clock(*p.ReadAt) + "."
	}
	return p
}

// drift says when lines were skipped and none taken since the last line taken: the log is read, but nothing in it parses (a changed logformat, or squid writing only its own
// messages). It stays until a line is taken, not until the next quiet pass.
func (p proxyLog) drift() string {
	if p.Untaken > 0 {
		return fmt.Sprintf("%d %s skipped and none taken since the last line taken: has the log format changed?", p.Untaken, plural(p.Untaken, "line"))
	}
	return ""
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

type strayRow struct {
	Host              string
	Requests, Refused int
	LastSeen          string
}

type gapRow struct{ From, To string }

// proxyBox is the status page's Proxy log box: the reading, the lines that belong to no run (an address no run's network held at that time: shown by host only, as no run's
// secrets can be taken out of their paths), and the stretches of the log that were lost.
type proxyBox struct {
	Log     proxyLog
	Drift   string
	Stray   []strayRow
	StrayN  int // unattributed requests in the window (today, UTC)
	Gaps    []gapRow
	Problem string
}

// Window is the day the list covers, in words: the egress tile's own (window).
func (proxyBox) Window() string { return window }

// StrayWords is what the unattributed list is, in words (strayWords).
func (proxyBox) StrayWords() string { return strayWords }

func (h *H) readProxyBox(ctx context.Context, pl proxyLog) proxyBox {
	b := proxyBox{Log: pl, Drift: pl.drift()}
	if pl.Dot == "n" {
		return b
	}
	rows, err := h.DB.Query(ctx, `SELECT host, sum(requests)::int, sum(refused)::int, max(last_seen) FROM ao.egress_hosts WHERE run_id=0 AND build_id=0 AND day=`+today+`
		GROUP BY host ORDER BY max(last_seen) DESC LIMIT 20`)
	if err != nil {
		b.Problem = "The unattributed lines cannot be read: " + oneLine(err.Error())
		return b
	}
	for rows.Next() {
		var r strayRow
		var at time.Time
		if rows.Scan(&r.Host, &r.Requests, &r.Refused, &at) == nil {
			r.LastSeen = h.clock(at)
			b.Stray = append(b.Stray, r)
		}
	}
	rows.Close()
	h.DB.QueryRow(ctx, `SELECT coalesce(sum(requests),0) FROM ao.egress_hosts WHERE run_id=0 AND build_id=0 AND day=`+today).Scan(&b.StrayN)
	rows, err = h.DB.Query(ctx, `SELECT gap_from, gap_to FROM ao.egress_gaps WHERE squid=$1 AND gap_to > now()-interval '7 days' ORDER BY gap_from DESC LIMIT 10`, h.Squid)
	if err != nil {
		b.Problem = "The gaps in the proxy's log cannot be read: " + oneLine(err.Error())
		return b
	}
	for rows.Next() {
		var f, t time.Time
		if rows.Scan(&f, &t) == nil {
			b.Gaps = append(b.Gaps, gapRow{h.clock(f), h.clock(t)})
		}
	}
	rows.Close()
	return b
}
