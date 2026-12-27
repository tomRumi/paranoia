package looks

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The states of a Line.
const (
	Waiting = "waiting"
	Looking = "looking"
	Found   = "found"
	Failed  = "failed"
)

// Line is what Health and get_health say under one alert about the deputy-owner's look at it.
type Line struct {
	State    string `json:"state"`
	Why      string `json:"why,omitempty"` // waiting: for what; failed: the reason
	Found    string `json:"found,omitempty"`
	Did      string `json:"did,omitempty"`
	Card     string `json:"card,omitempty"`
	Run      int64  `json:"run,omitempty"`
	Chat     int64  `json:"session,omitempty"` // 0 once the session is deleted
	ReadOnly bool   `json:"run_was_read_only,omitempty"`
}

// ReadOnlyWords is what a finding of a read-only run is said with.
const ReadOnlyWords = "The run was read-only, so it could repair nothing and file no card."

// Board is the lines of the alerts asked about, and why no look can start at all when the owner's switch is the reason.
type Board struct {
	Off   string // "" unless runs nobody asked for are off or the rule cannot be read
	Lines map[int64]Line
}

// View reads the board of the alerts ids. An alert with no look and no reason to get one (closed, or of a cause that wakes nobody) has no line.
func View(ctx context.Context, db *pgxpool.Pool, unattended func(context.Context) (bool, error), now time.Time, ids []int64) (Board, error) {
	b := Board{Lines: map[int64]Line{}}
	why, off, err := Waits(ctx, db, unattended, now)
	if err != nil {
		return b, err
	}
	if off {
		b.Off = "An alert wakes nobody: " + why + "."
	}
	rows, err := db.Query(ctx, `SELECT i.alert_id, l.state, l.reason, i.found, i.did, i.card, i.found_at IS NOT NULL, coalesce(l.run_id, (SELECT max(id) FROM ao.runs WHERE chat_id=l.chat_id), 0), coalesce(l.chat_id,0),
			coalesce(l.read_only OR (SELECT mode='ro' FROM ao.runs WHERE chat_id=l.chat_id ORDER BY id DESC LIMIT 1), false)
		FROM ao.alert_look_items i JOIN ao.alert_looks l ON l.id=i.look_id WHERE i.alert_id=ANY($1) AND `+covered+` ORDER BY l.id`, ids)
	if err != nil {
		return b, err
	}
	var id int64
	var state, reason string
	var written bool
	var x Line
	if _, err := pgx.ForEachRow(rows, []any{&id, &state, &reason, &x.Found, &x.Did, &x.Card, &written, &x.Run, &x.Chat, &x.ReadOnly}, func() error {
		n := x
		switch {
		case written:
			n.State = Found
		case state == "going":
			n.State = Looking
		default:
			n.State, n.Why = Failed, reason
		}
		b.Lines[id] = n
		return nil
	}); err != nil {
		return b, err
	}
	var going bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ao.alert_looks WHERE state='going')`).Scan(&going); err != nil {
		return b, err
	}
	var provider int64
	if err := db.QueryRow(ctx, `SELECT coalesce((SELECT av.provider_id FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1), 0)`, agent).Scan(&provider); err != nil {
		return b, err
	}
	hours := Hours(ctx, db)
	rows, err = db.Query(ctx, `SELECT a.id, a.cause, (SELECT max(l.started_at) FROM ao.alert_looks l JOIN ao.alert_look_items i ON i.look_id=l.id JOIN ao.alerts o ON o.id=i.alert_id WHERE o.key=a.key AND `+covered+`)
		FROM ao.alerts a WHERE a.id=ANY($1) AND a.resolved_at IS NULL AND a.key <> $2`, ids, fmt.Sprintf("provider.limit:%d", provider))
	if err != nil {
		return b, err
	}
	var cause string
	var last *time.Time
	_, err = pgx.ForEachRow(rows, []any{&id, &cause, &last}, func() error {
		if _, has := b.Lines[id]; has || slices.Contains(NoWake, cause) {
			return nil
		}
		w := why
		switch {
		case w != "":
		case going:
			w = "a look at other alerts is going; this one is in the next"
		case last != nil && last.Add(time.Duration(hours)*time.Hour).After(now):
			w = fmt.Sprintf("this problem was looked at %s and is looked at again after %s, or with the next look at another alert",
				stamp(*last), stamp(last.Add(time.Duration(hours)*time.Hour)))
		default:
			w = "a look starts once the alert has been open for a minute"
		}
		b.Lines[id] = Line{State: Waiting, Why: w}
		return nil
	})
	return b, err
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }
