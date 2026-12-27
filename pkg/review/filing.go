package review

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/report"
)

// Filing is what a proposal names beside its text.
type Filing struct {
	Project, Title string
	Cards          []string
	Figure         string
	At             Place
	Required       bool // the weekly review files nothing without evidence cards and a figure
}

// Record is a checked filing, ready to be stored with its card.
type Record struct {
	Filing
	ids    []int64
	before Value
	at     time.Time
}

// Check refuses a filing that names a card that is not there or has not run, or a figure the report does not have, and measures the figure.
func Check(ctx context.Context, db DB, f Filing, now time.Time) (*Record, error) {
	r := &Record{Filing: f, at: now}
	var keys []string
	for _, k := range f.Cards {
		if k = strings.ToUpper(strings.TrimSpace(k)); k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	r.Cards = keys
	if f.Required && len(keys) == 0 {
		return nil, errors.New("refused: a proposal of the weekly review names its evidence cards (cards)")
	}
	if f.Required && f.Figure == "" {
		return nil, fmt.Errorf("refused: a proposal of the weekly review names the figure of the report that should move (figure: name, project, step); the names are %s", strings.Join(Figures, ", "))
	}
	for _, k := range keys {
		var id int64
		var ran bool
		err := db.QueryRow(ctx, `SELECT c.id, EXISTS (SELECT 1 FROM ao.runs r WHERE r.card_id=c.id AND r.created_at >= $2) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id
			WHERE upper(p.prefix||'-'||c.no)=$1`, k, now.Add(-Window)).Scan(&id, &ran)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, fmt.Errorf("refused: there is no card %s", k)
		case err != nil:
			return nil, err
		case !ran:
			return nil, fmt.Errorf("refused: %s had no run in the last 28 days, so it is no evidence of what happens now", k)
		}
		r.ids = append(r.ids, id)
	}
	if f.Figure == "" {
		return r, nil
	}
	if !slices.Contains(Figures, f.Figure) {
		return nil, fmt.Errorf("refused: %q is no figure of the report; the names are %s", f.Figure, strings.Join(Figures, ", "))
	}
	rep, err := report.Load(ctx, db, now.Add(-Window), now)
	if err != nil {
		return nil, err
	}
	places := Places(rep)
	i := slices.IndexFunc(places, func(p Place) bool { return p.Project == f.At.Project && strings.EqualFold(p.Step, f.At.Step) })
	if i >= 0 {
		r.At = places[i]
		r.before = Measure(rep, r.At, f.Figure)
	}
	if i < 0 || r.before.Den <= 0 {
		var names []string
		for _, p := range places {
			if p.Project == f.At.Project {
				names = append(names, p.Step)
			}
		}
		return nil, fmt.Errorf("refused: the report has no data for %s of project %q, step %q in the last 28 days; its steps with data: %s", FigureWords(f.Figure), f.At.Project, f.At.Step, strings.Join(names, ", "))
	}
	return r, nil
}

// Text is what the card says of its evidence and figure.
func (r *Record) Text() string {
	var b strings.Builder
	if len(r.Cards) > 0 {
		b.WriteString("\n\n## Evidence cards\n\n" + strings.Join(r.Cards, ", "))
	}
	if r.Figure != "" {
		fmt.Fprintf(&b, "\n\n## The figure that should move\n\n%s, project %s. Before: %s in the 28 days before %s. Paranoia counts it again for the 28 days from the day this card is Done.",
			FigureWords(r.Figure), r.At, r.before.Words(r.Figure), r.at.UTC().Format("2 January 2006"))
	}
	return b.String()
}

// title is a title without case, spacing and punctuation.
func title(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return unicode.ToLower(c)
		}
		return -1
	}, s)
}

// Store runs in the transaction that makes the card: it refuses a repeat of a proposal that is not Done and writes the record. The lock makes two filings at once one card.
func (r *Record) Store(ctx context.Context, tx pgx.Tx, card int64) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ao.card_proposals'))`); err != nil {
		return err
	}
	all, err := Proposals(ctx, tx)
	if err != nil {
		return err
	}
	for _, p := range all {
		if p.ID == card || p.Done() {
			continue
		}
		var why string
		switch {
		case p.Project == r.Project && title(p.Title) == title(r.Title):
			why = "has the same title"
		case len(r.Cards) > 0 && !slices.ContainsFunc(r.Cards, func(k string) bool { return !slices.Contains(p.Evidence, k) }):
			why = "already names all these evidence cards"
		default:
			continue
		}
		state := "it is not Done yet"
		if p.Closed != "" {
			state = "it was closed: " + p.Closed
		}
		return fmt.Errorf("refused: the proposal %s %q %s; %s. Comment on it if there is something new", p.Key, p.Title, why, state)
	}
	_, err = tx.Exec(ctx, `INSERT INTO ao.card_proposals(card_id, evidence, figure, project, step, before_num, before_den, measured_at) VALUES ($1,coalesce($2,'{}'::bigint[]),$3,$4,$5,$6,$7,$8)`,
		card, r.ids, r.Figure, r.At.Project, r.At.Step, r.before.Num, r.before.Den, r.at)
	return err
}
