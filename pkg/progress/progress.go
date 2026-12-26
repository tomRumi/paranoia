// Package progress holds the TWO limits a run has (owner, 13 Nov), and nothing else: no turn cap, no token cap, no spend cap, no time limit per node.
//   - NO PROGRESS: a live run with no log line or tool call for N minutes is hung (setting no_progress_minutes, Setup > Limits, 30 until the owner sets it).
//   - HORIZON: a run that has lived H hours is stopped, working or not (setting run_horizon_hours, beside N, 6 until the owner sets it); the card is Blocked, tagged OWNER.
//
// Progress is the run's latest log line (ao.log_lines, written from the harness's event stream) or its latest tool call (ao.tool_calls, written by the broker). A run with neither has made
// progress at its start.
//
// A step inside ONE tool call writes no line until it returns: the harness's stream gives a line when a call starts and one when it ends, and nothing between (a Bash call of 120 s in the
// bench runs had 120 s between its two lines). So a run whose tool call is OPEN counts as making progress, however long the call takes: the last log line is a call that started and has no end
// line yet, or the broker holds a call of the run that was sent and has no answer. The limit is for a run that has gone quiet BETWEEN calls (a model that never answers, an agent that stopped).
// A tool that itself hangs is not collected by this rule; that is the price of the simplest rule that never kills a long build.
package progress

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/cut"
)

// SettingKey is the one setting row (migration 0711 puts 30 there).
const (
	SettingKey  = "no_progress_minutes"
	HorizonKey  = "run_horizon_hours"
	HorizonTag  = "OWNER" // the card's tag when the horizon ended the run
	ProgressTag = "AGENT"
)

// DB is what the rule asks of the database: a pool or a transaction.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Minutes reads N. A missing or unusable row is an error in words: the rule then judges nothing (a run is never ended on a guess).
func Minutes(ctx context.Context, q DB) (int, error) {
	var n *int
	if err := q.QueryRow(ctx, `SELECT (value #>> '{}')::int FROM ao.settings WHERE key=$1`, SettingKey).Scan(&n); err != nil || n == nil || *n < 1 {
		return 0, fmt.Errorf("the no-progress limit (setting %s on the Limits page) is not set to a number of minutes", SettingKey)
	}
	return *n, nil
}

// Hours reads H, the horizon, in hours; an error in words when it is not set.
func Hours(ctx context.Context, q DB) (int, error) {
	var n *int
	if err := q.QueryRow(ctx, `SELECT (value #>> '{}')::int FROM ao.settings WHERE key=$1`, HorizonKey).Scan(&n); err != nil || n == nil || *n < 1 {
		return 0, fmt.Errorf("the run horizon (setting %s on the Limits page) is not set to a number of hours", HorizonKey)
	}
	return *n, nil
}

// Verdict is what one look at a live run found.
type Verdict struct {
	Hung  bool   // the run is to be stopped
	Tag   string // the card's Blocked tag: ProgressTag, or HorizonTag
	Words string // no progress: "no progress for 30 minutes (last: 14:02:11 UTC, Bash ok)"; horizon: "ran 6 h without finishing"
}

// Check judges one live run now, by the database's clock. unit is the length of a "minute" (a minute; tests use a second); an hour is 60 of them. An error means it could not tell, and the
// run is left alone.
func Check(ctx context.Context, db DB, unit time.Duration, runID int64, clean func(string) (string, error)) (Verdict, error) {
	n, err := Minutes(ctx, db)
	if err != nil {
		return Verdict{}, err
	}
	h, err := Hours(ctx, db)
	if err != nil {
		return Verdict{}, err
	}
	var age float64
	if err := db.QueryRow(ctx, `SELECT extract(epoch FROM now() - coalesce(started_at, created_at)) FROM ao.runs WHERE id=$1`, runID).Scan(&age); err != nil {
		return Verdict{}, fmt.Errorf("the run's age cannot be read: %w", err)
	}
	if age >= float64(h)*60*unit.Seconds() { // in seconds as floats: a huge setting (the tests set one) must not overflow a Duration into the past
		return Verdict{Hung: true, Tag: HorizonTag, Words: fmt.Sprintf("ran %d h without finishing", h)}, nil
	}
	var silent float64
	var last time.Time
	var text string
	var open bool
	err = db.QueryRow(ctx, `SELECT extract(epoch FROM now() - t.at), t.at, t.text,
			coalesce((SELECT l.kind='tool' AND l.text !~ '^result (ok|failed)$' AND l.text !~ ' (ok|failed)$' FROM ao.log_lines l WHERE l.run_id=$1 ORDER BY l.seq DESC LIMIT 1), false)
			OR EXISTS (SELECT 1 FROM ao.tool_calls c WHERE c.run_id=$1 AND c.status='sent')
		FROM ((SELECT at, text FROM ao.log_lines WHERE run_id=$1 ORDER BY seq DESC LIMIT 1)
			UNION ALL (SELECT at, server||'.'||tool FROM ao.tool_calls WHERE run_id=$1 ORDER BY id DESC LIMIT 1)
			UNION ALL (SELECT coalesce(started_at, created_at), '' FROM ao.runs WHERE id=$1)) t ORDER BY t.at DESC LIMIT 1`, runID).Scan(&silent, &last, &text, &open)
	if err != nil {
		return Verdict{}, fmt.Errorf("the run's last progress cannot be read: %w", err)
	}
	if open || silent < float64(n)*unit.Seconds() {
		return Verdict{}, nil
	}
	if text != "" {
		if text, err = clean(text); err != nil { // the line is the agent's: unless its secrets are taken out, the reason does not quote it
			text = "not quoted, its secrets could not be checked"
		}
	}
	text = cut.Keep(text)
	if text == "" {
		text = "nothing yet"
	}
	return Verdict{Hung: true, Tag: ProgressTag, Words: fmt.Sprintf("no progress for %d minutes (last: %s UTC, %s)", n, last.UTC().Format("15:04:05"), text)}, nil
}
