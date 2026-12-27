// Package hold is the wait for a model subscription's limit (PAR-187): a provider whose limit is reached is held, and no run of it starts until the hold ends. The harness says that a run
// met a limit (the report's "limit", harness/lib/common.sh); this package reads the time it names, keeps the hold on the provider's row and words it.
//
// A hold with a named time ends when that time passes. One without a time is tried again after the back-off: one run goes first (Probe), the others wait for it, and the episode ends when
// such a run ends well, or when the back-off is over and nothing waits for it any more.
package hold

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DB is what the package asks of a database, a transaction or the engine's transaction.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Limit is the "limit" of a run's report. The report is a file the agent could write: every field is bounded here.
type Limit struct {
	Kind     string `json:"kind"`
	ResetsAt int64  `json:"resets_at"` // epoch seconds, 0: the CLI gave none
	Text     string `json:"text"`      // the provider's words
}

const (
	Longest  = 8 * 24 * time.Hour // a named time further ahead is not believed (the longest window is a week)
	justNow  = time.Hour          // a clock time that passed this recently is now, not tomorrow
	shortest = 5 * time.Second    // the shortest hold on a named time
	// SeenFor is how long a hold without a time stays on after the last work it held back: held cards come back every 30 s.
	SeenFor = 2 * time.Minute
)

var kinds = map[string]bool{"session limit": true, "weekly limit": true, "Opus limit": true, "Sonnet limit": true, "spend limit": true, "usage limit": true}

// FromReport is the limit a run's report names, nil when it names none.
func FromReport(report []byte) *Limit {
	var r struct {
		Limit *Limit `json:"limit"`
	}
	if len(report) == 0 || json.Unmarshal(report, &r) != nil || r.Limit == nil {
		return nil
	}
	if !kinds[r.Limit.Kind] {
		r.Limit.Kind = "usage limit"
	}
	return r.Limit
}

var (
	epochRe = regexp.MustCompile(`\|(\d{10})\b`)
	// "resets 1:40am (UTC)", "resets Dec 27, 1am (UTC)", "resets Jan 2, 2027, 3pm (Europe/Berlin)"
	resetsRe = regexp.MustCompile(`resets (?:at )?(?:([A-Z][a-z]{2}) (\d{1,2}),? (?:(\d{4}),? )?(?:at )?)?(\d{1,2})(?::(\d{2}))? ?([ap]m)(?: \(([A-Za-z0-9_+\-/]+)\))?`)
)

// Reset is the time the limit ends, as far as the provider named one that can be believed.
func (l Limit) Reset(now time.Time) (time.Time, bool) {
	at, ok := l.named(now)
	if !ok || at.After(now.Add(Longest)) {
		return time.Time{}, false
	}
	if at.Before(now) {
		at = now
	}
	return at, true
}

func (l Limit) named(now time.Time) (time.Time, bool) {
	if l.ResetsAt > 0 {
		return time.Unix(l.ResetsAt, 0), true
	}
	if m := epochRe.FindStringSubmatch(l.Text); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return time.Unix(n, 0), true
	}
	m := resetsRe.FindStringSubmatch(l.Text)
	if m == nil {
		return time.Time{}, false
	}
	loc := time.UTC
	if z := m[7]; z != "" && z != "UTC" {
		var err error
		if loc, err = time.LoadLocation(z); err != nil {
			return time.Time{}, false
		}
	}
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}, false
	}
	hour %= 12
	if m[6] == "pm" {
		hour += 12
	}
	n := now.In(loc)
	if m[1] == "" {
		at := time.Date(n.Year(), n.Month(), n.Day(), hour, minute, 0, 0, loc)
		switch {
		case at.Before(now.Add(-justNow)):
			at = at.AddDate(0, 0, 1)
		case at.After(now.Add(24*time.Hour - justNow)): // 11:50pm read at 00:10
			at = at.AddDate(0, 0, -1)
		}
		return at, true
	}
	mon, err := time.Parse("Jan", m[1])
	if err != nil {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(m[2])
	year := n.Year()
	if m[3] != "" {
		year, _ = strconv.Atoi(m[3])
	}
	at := time.Date(year, mon.Month(), day, hour, minute, 0, 0, loc)
	if m[3] == "" && at.Before(now.AddDate(0, -6, 0)) {
		at = at.AddDate(1, 0, 0)
	}
	return at, true
}

// State is a provider's hold.
type State struct {
	Provider     string
	Kind         string
	Since, Until time.Time
	Timed        bool
	Seen         *time.Time
}

// Active says whether the episode is still on.
func (s State) Active(now time.Time) bool {
	return !s.Since.IsZero() && (s.Until.After(now) || !s.Timed && s.Seen != nil && now.Sub(*s.Seen) < SeenFor)
}

// Holds says whether no run may start now. An expired hold without a time holds nothing: the run that starts is its probe.
func (s State) Holds(now time.Time) bool { return !s.Since.IsZero() && s.Until.After(now) }

var berlin = func() *time.Location {
	if l, err := time.LoadLocation("Europe/Berlin"); err == nil {
		return l
	}
	return time.UTC
}()

// Clock is t on the owner's clock: the time of day, with the date when it is not today.
func Clock(t, now time.Time) string {
	t, now = t.In(berlin), now.In(berlin)
	if t.YearDay() != now.YearDay() || t.Year() != now.Year() {
		return t.Format("Jan 2 15:04 MST")
	}
	return t.Format("15:04 MST")
}

// Words is what a card, a turn and the alert say about the hold.
func (s State) Words(now time.Time) string {
	verb := "tries again at"
	if s.Timed {
		verb = "goes on at"
	}
	return fmt.Sprintf("%s: the %s is reached, %s %s", s.Provider, s.Kind, verb, Clock(s.Until, now))
}

const cols = `name, coalesce(hold_kind,''), coalesce(hold_since,'epoch'), coalesce(hold_until,'epoch'), hold_timed, hold_seen, hold_since IS NOT NULL`

// scan reads one row of cols.
func scan(row pgx.Row) (State, error) {
	var s State
	var on bool
	err := row.Scan(&s.Provider, &s.Kind, &s.Since, &s.Until, &s.Timed, &s.Seen, &on)
	if !on {
		s.Since = time.Time{}
	}
	return s, err
}

// Get is the provider's hold (Since zero: none).
func Get(ctx context.Context, db DB, provider int64) (State, error) {
	s, err := scan(db.QueryRow(ctx, `SELECT `+cols+` FROM ao.providers WHERE id=$1`, provider))
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, nil
	}
	return s, err
}

// OfAgent is the provider of the agent's current version and its hold; 0 when there is no such agent.
func OfAgent(ctx context.Context, db DB, agent string) (int64, State, error) {
	var id int64
	err := db.QueryRow(ctx, `SELECT av.provider_id FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1 AND a.archived_at IS NULL`, agent).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, State{}, nil
	} else if err != nil {
		return 0, State{}, err
	}
	s, err := Get(ctx, db, id)
	return id, s, err
}

// Agent is the hold as one agent's work meets it: the provider of its current version.
type Agent struct {
	DB   DB
	Name string
}

// State is the hold of the agent's provider.
func (a Agent) State(ctx context.Context) (State, error) {
	_, s, err := OfAgent(ctx, a.DB, a.Name)
	return s, err
}

// Seen is Seen for the agent's provider.
func (a Agent) Seen(ctx context.Context, now time.Time) error {
	id, _, err := OfAgent(ctx, a.DB, a.Name)
	if err != nil {
		return err
	}
	return Seen(ctx, a.DB, id, now)
}

// Probe is Probe for the agent's provider.
func (a Agent) Probe(ctx context.Context, now time.Time) error {
	id, _, err := OfAgent(ctx, a.DB, a.Name)
	if err != nil {
		return err
	}
	return Probe(ctx, a.DB, id, a.Backoff(ctx), now)
}

// Backoff is Backoff.
func (a Agent) Backoff(ctx context.Context) time.Duration { return Backoff(ctx, a.DB) }

// Backoff is the owner's wait before a provider is tried again (Settings, backoff_minutes; 5).
func Backoff(ctx context.Context, db DB) time.Duration {
	n := 5
	db.QueryRow(ctx, `SELECT (value #>> '{}')::int FROM ao.settings WHERE key='backoff_minutes'`).Scan(&n)
	return time.Duration(n) * time.Minute
}

// Set records that a run of the provider met the limit. A running episode keeps its beginning; of two named times the later one stays, and a named time is never replaced by a guess.
func Set(ctx context.Context, db DB, provider int64, l Limit, backoff time.Duration, now time.Time) (State, error) {
	s, err := scan(db.QueryRow(ctx, `SELECT `+cols+` FROM ao.providers WHERE id=$1 FOR NO KEY UPDATE`, provider))
	if err != nil {
		return State{}, err
	}
	if !s.Active(now) {
		s = State{Provider: s.Provider}
	}
	if s.Since.IsZero() {
		s.Since = now
	}
	at, named := l.Reset(now)
	if named && at.Before(now.Add(shortest)) { // the limit was still on a moment ago: not at once again
		at = now.Add(shortest)
	}
	switch {
	case named && (!s.Timed || at.After(s.Until)):
		s.Until, s.Timed, s.Kind = at, true, l.Kind
	case !named && !(s.Timed && s.Until.After(now)):
		s.Until, s.Timed, s.Kind = now.Add(backoff), false, l.Kind
	}
	s.Seen = &now
	_, err = db.Exec(ctx, `UPDATE ao.providers SET hold_since=$2, hold_until=$3, hold_timed=$4, hold_kind=$5, hold_seen=$6 WHERE id=$1`, provider, s.Since, s.Until, s.Timed, s.Kind, now)
	return s, err
}

// Seen records that work was held back now.
func Seen(ctx context.Context, db DB, provider int64, now time.Time) error {
	_, err := db.Exec(ctx, `UPDATE ao.providers SET hold_seen=$2 WHERE id=$1 AND hold_since IS NOT NULL`, provider, now)
	return err
}

// Probe is called when a run of the provider starts: on an expired hold without a time this run goes first, and the others wait one more back-off for it.
func Probe(ctx context.Context, db DB, provider int64, backoff time.Duration, now time.Time) error {
	_, err := db.Exec(ctx, `UPDATE ao.providers SET hold_until=$2, hold_seen=$3 WHERE id=$1 AND hold_since IS NOT NULL AND NOT hold_timed AND hold_until<=$3 AND hold_seen>$4`,
		provider, now.Add(backoff), now, now.Add(-SeenFor))
	return err
}

// Clear is the SQL that ends a hold, for a SET list.
const Clear = `hold_since=NULL, hold_until=NULL, hold_seen=NULL, hold_kind=NULL, hold_timed=false`

// Passed ends a hold without a time when a run that started during it ended well: the limit is free.
func Passed(ctx context.Context, db DB, run int64) error {
	_, err := db.Exec(ctx, `UPDATE ao.providers p SET `+Clear+` FROM ao.runs r WHERE r.id=$1 AND p.id=r.provider_id AND NOT p.hold_timed AND r.started_at>p.hold_since`, run)
	return err
}
