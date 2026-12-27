// Package progress holds the TWO limits a run has (owner, 13 Nov), and nothing else: no turn cap, no token cap, no spend cap, no time limit per node.
//   - NO PROGRESS: a live run with no log line or tool call for N minutes is hung (setting no_progress_minutes, Setup > Limits, 30 until the owner sets it).
//   - HORIZON: a run that has lived H hours is stopped, working or not (setting run_horizon_hours, beside N, 6 until the owner sets it); the card is Blocked, tagged OWNER.
//
// Progress is the run's latest log line (ao.log_lines, written from the harness's event stream) or its latest tool call (ao.tool_calls, written by the broker). A run with neither has made
// progress at its start.
//
// Two things write no line while they work, so they count as progress however long they take; the horizon still ends the run.
//   - A step inside ONE tool call: the harness gives a line when a call starts and one when it ends, and nothing between (a Bash call of 120 s in the bench runs had 120 s between its two
//     lines). A call is OPEN when the last line is a call that started, or the broker holds a call of the run that was sent and has no answer. A helper writes lines of its own ("helper: ..."),
//     which do not hide the agent's open call: the agent's own last line is asked too.
//   - A BACKGROUND JOB (a command or a helper the agent started and did not wait for): the harness writes the whole list of open jobs at each change ("background jobs: N open: a | b",
//     "background jobs: none open", kind wait), and the newest such line decides. Claude reports them; Pi does not, so a Pi run is judged by its lines and calls alone.
//
// A RESULT HANDED IN changes this: the run waits for nothing. Once submit_result was accepted, neither an open job nor a helper's lines or calls count: when the agent has no call of its own
// open and wrote nothing of its own for N minutes, the run is ended (Done: its result is taken, nothing is blocked). The line of a turn's end is not asked for: the Claude CLI writes none while
// a background helper is open. The horizon ends such a run the same way. A new wake is a new run with no result of its own.
//
// The limit is for a run that has gone quiet between calls with no job open (a model that never answers, an agent that stopped). A tool or a job that itself hangs is not collected by this rule;
// that is the price of the simplest rule that never kills a long build.
package progress

import (
	"context"
	"fmt"
	"strconv"
	"strings"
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
	Done  bool   // the run is to be ended and its handed-in result taken; Hung is false then, and there is no tag
	Words string // done: what was still open. No progress: "no progress for 30 minutes (last: 14:02:11 UTC, Bash ok)"; horizon: "ran 6 h without finishing", with the open background job if there is one
}

// reportsJobs is the harness that writes the background job lines: only for its runs can "no background job" be said.
const reportsJobs = "claude"

// state is what the run's log and tool calls say now.
type state struct {
	last     time.Time // the latest line or tool call of any kind, else the run's start
	silent   float64   // seconds since last
	text     string    // what to quote for it: never a job line
	jobs     string    // the newest job line when it names open jobs, else ""
	call     bool      // a tool call is open
	ownKind  string    // the kind of the agent's own last line: no job line, no helper's
	ownCall  bool      // ... which is a call that started
	waitFrom time.Time // while jobs are open: the later of the agent's last line and the first job line since none was open
	harness  string
	handed   bool    // the run's result was accepted (submit_result wrote it on the run's row)
	idle     float64 // seconds since the agent's own last line
}

const jobsNone, jobsPrefix = "background jobs: none open", "background jobs: "

// A helper's call that no line ended is dead once a later job line says that nothing is open (a helper that was killed).
const look = `WITH l AS (SELECT seq, at, kind, text, kind='wait' AND starts_with(text, '` + jobsPrefix + `') AS job, starts_with(text, 'helper: ') AS helper,
		kind='tool' AND text !~ '^result (ok|failed)$' AND text !~ ' (ok|failed)$' AS call FROM ao.log_lines WHERE run_id=$1),
	job AS (SELECT text FROM l WHERE job ORDER BY seq DESC LIMIT 1),
	own AS (SELECT at, kind, call FROM l WHERE NOT job AND NOT helper ORDER BY seq DESC LIMIT 1),
	line AS (SELECT seq, text, helper, call FROM l WHERE NOT job ORDER BY seq DESC LIMIT 1),
	none AS (SELECT coalesce(max(seq), 0) AS seq FROM l WHERE job AND text='` + jobsNone + `'),
	stretch AS (SELECT min(l.at) AS at FROM l, none WHERE l.job AND l.seq > none.seq),
	latest AS (SELECT t.at, t.text FROM ((SELECT at, CASE WHEN job THEN coalesce((SELECT text FROM line), '') ELSE text END AS text FROM l ORDER BY seq DESC LIMIT 1)
		UNION ALL (SELECT at, server||'.'||tool FROM ao.tool_calls WHERE run_id=$1 ORDER BY id DESC LIMIT 1)
		UNION ALL (SELECT coalesce(started_at, created_at), '' FROM ao.runs WHERE id=$1)) t ORDER BY t.at DESC LIMIT 1)
	SELECT latest.at, extract(epoch FROM now() - latest.at), latest.text,
		coalesce((SELECT text FROM job WHERE text<>'` + jobsNone + `'), ''),
		coalesce((SELECT call FROM own), false) OR coalesce((SELECT line.call AND line.helper AND line.seq > none.seq FROM line, none), false)
			OR EXISTS (SELECT 1 FROM ao.tool_calls c WHERE c.run_id=$1 AND c.status='sent'),
		coalesce((SELECT kind FROM own), ''), coalesce((SELECT call FROM own), false),
		coalesce(greatest((SELECT at FROM own), (SELECT at FROM stretch)), latest.at),
		h.name, coalesce(r.result->>'verdict', '')<>'', coalesce(extract(epoch FROM now() - (SELECT at FROM own)), 0)
	FROM latest, ao.runs r JOIN ao.harness_versions h ON h.id=r.harness_version_id WHERE r.id=$1`

func read(ctx context.Context, db DB, runID int64) (state, error) {
	var s state
	err := db.QueryRow(ctx, look, runID).Scan(&s.last, &s.silent, &s.text, &s.jobs, &s.call, &s.ownKind, &s.ownCall, &s.waitFrom, &s.harness, &s.handed, &s.idle)
	if err != nil {
		return state{}, fmt.Errorf("the run's last progress cannot be read: %w", err)
	}
	return s, nil
}

// Wait is a run that does nothing but wait for its background jobs.
type Wait struct {
	Job   string    // the first job's description: the agent's text, whose secrets the caller takes out before showing it
	More  int       // how many further jobs are open
	Since time.Time // since when the agent has waited
}

// job reads a line "background jobs: N open: a | b".
func job(line string) (first string, more int) {
	count, list, ok := strings.Cut(strings.TrimPrefix(line, jobsPrefix), " open: ")
	if !ok {
		return line, 0
	}
	first, _, _ = strings.Cut(list, " | ")
	if n, err := strconv.Atoi(count); err == nil && n > 1 {
		more = n - 1
	}
	return first, more
}

// Waiting says whether the run waits now: a job is open and the agent's own last line is its words or the end of a turn. It does not look at the run's status.
func Waiting(ctx context.Context, db DB, runID int64) (Wait, bool, error) {
	s, err := read(ctx, db, runID)
	if err != nil || s.jobs == "" || (s.ownKind != "a" && s.ownKind != "step_end") {
		return Wait{}, false, err
	}
	first, more := job(s.jobs)
	return Wait{Job: first, More: more, Since: s.waitFrom}, true, nil
}

// quoted is the agent's text as a reason may hold it: secrets taken out, or not quoted at all.
func quoted(text string, clean func(string) (string, error)) string {
	if text != "" {
		var err error
		if text, err = clean(text); err != nil {
			return "not quoted, its secrets could not be checked"
		}
	}
	return cut.Keep(text)
}

// stillOpen is the open background job as a reason names it, "" when there is none.
func (s state) stillOpen(clean func(string) (string, error)) string {
	if s.jobs == "" {
		return ""
	}
	first, more := job(s.jobs)
	also := ""
	if more > 0 {
		also = fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("a background job was still open: %s%s", quoted(first, clean), also)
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
	aged := age >= float64(h)*60*unit.Seconds() // in seconds as floats: a huge setting (the tests set one) must not overflow a Duration into the past
	s, err := read(ctx, db, runID)
	if err != nil && !aged { // the horizon holds whether the log can be read or not
		return Verdict{}, err
	}
	quiet := float64(n) * unit.Seconds()
	if err == nil && s.handed && (aged || !s.ownCall && s.idle >= quiet) {
		words := fmt.Sprintf("its result was handed in and the agent had written nothing of its own for %d minutes", n)
		if aged {
			words = fmt.Sprintf("its result was handed in and it had run %d h", h)
		}
		if open := s.stillOpen(clean); open != "" {
			words += " (" + open + ")"
		}
		return Verdict{Done: true, Words: words}, nil
	}
	if aged {
		words := fmt.Sprintf("ran %d h without finishing", h)
		if open := s.stillOpen(clean); err == nil && open != "" {
			words += " (" + open + ")"
		}
		return Verdict{Hung: true, Tag: HorizonTag, Words: words}, nil
	}
	if s.jobs != "" || s.call || s.silent < quiet {
		return Verdict{}, nil
	}
	text := quoted(s.text, clean)
	if text == "" {
		text = "nothing yet"
	}
	words := fmt.Sprintf("no progress for %d minutes", n)
	if s.ownKind == "step_end" && s.harness == reportsJobs {
		words += "; the turn had ended with no background job open"
	}
	return Verdict{Hung: true, Tag: ProgressTag, Words: fmt.Sprintf("%s (last: %s UTC, %s)", words, s.last.UTC().Format("15:04:05"), text)}, nil
}
