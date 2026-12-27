package review

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/report"
	"agent_orchestrator/pkg/store"
)

// Proposal is a card the deputy-owner proposed.
type Proposal struct {
	ID                  int64
	Key, Title, Project string
	State               string
	Closed              string   // why it was closed, in words, the note quoted and cut; "": it is not closed
	Evidence            []string // card keys
	Figure              string   // "": it names none
	At                  Place    // the figure's step
	Before              Value
	Measured, DoneAt    time.Time // DoneAt: the newest time it reached Done, zero unless it is Done now
	storedFrom          time.Time
	stored              Value
}

// Done: the card is finished.
func (p Proposal) Done() bool { return p.State == "done" }

// Proposals are the deputy-owner's, newest first: those filed with a row of card_proposals, and older ones by the words file_proposal has always begun them with.
func Proposals(ctx context.Context, db DB) ([]Proposal, error) {
	rows, err := db.Query(ctx, `SELECT c.id, p.prefix||'-'||c.no, c.title, p.slug, c.state, c.backlog_list,
			(SELECT h.after FROM ao.history h WHERE h.card_id=c.id AND h.action='card.closed' ORDER BY h.id DESC LIMIT 1),
			(SELECT max(h.at) FROM ao.history h WHERE h.card_id=c.id AND h.action='card.done' AND c.state='done'),
			coalesce(array(SELECT ep.prefix||'-'||e.no FROM unnest(x.evidence) i JOIN ao.cards e ON e.id=i JOIN ao.projects ep ON ep.id=e.project_id ORDER BY 1), '{}'),
			coalesce(x.figure,''), coalesce(x.project,''), coalesce(x.step,''), coalesce(x.before_num,0), coalesce(x.before_den,0), x.measured_at, x.after_from, coalesce(x.after_num,0), coalesce(x.after_den,0)
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id JOIN ao.actors a ON a.id=c.created_by LEFT JOIN ao.card_proposals x ON x.card_id=c.id
		WHERE a.name='deputy-owner' AND (x.card_id IS NOT NULL OR c.body_md LIKE 'Proposed by the deputy-owner.%')
		ORDER BY c.id DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Proposal, error) {
		var p Proposal
		var list string
		var closed []byte
		var done, measured, from *time.Time
		err := row.Scan(&p.ID, &p.Key, &p.Title, &p.Project, &p.State, &list, &closed, &done, &p.Evidence, &p.Figure, &p.At.Project, &p.At.Step, &p.Before.Num, &p.Before.Den, &measured,
			&from, &p.stored.Num, &p.stored.Den)
		if err != nil {
			return p, err
		}
		if list == "closed" {
			var c store.Closing
			_ = json.Unmarshal(closed, &c)
			p.Closed = c.Words()
			if c.Note != "" {
				p.Closed += ". " + quote(strings.TrimRight(c.Note, "."), maxReason)
			}
			if p.Closed == "" {
				p.Closed = "no reason recorded"
			}
		}
		for at, to := range map[**time.Time]*time.Time{&done: &p.DoneAt, &measured: &p.Measured, &from: &p.storedFrom} {
			if *at != nil {
				*to = **at
			}
		}
		return p, nil
	})
}

// For are the proposals made for a finding: they name one of its cards, and no other step's figure.
func For(f Finding, all []Proposal) []Proposal {
	var out []Proposal
	for _, p := range all {
		if (p.Figure == "" || p.At == f.Place) && slices.ContainsFunc(f.Cards, func(k string) bool { return slices.Contains(p.Evidence, k) }) {
			out = append(out, p)
		}
	}
	return out
}

// Improvement is a finished proposal with a figure: what it was before and what it is in the 28 days from Done.
type Improvement struct {
	Proposal
	After Value
	Days  int // of the 28 that have passed
}

// improvements kept on the report and in the message
const maxImprovements = 20

// Improvements counts the "after" of each finished proposal. Once its 28 days are over the value is stored and not counted again.
func Improvements(ctx context.Context, db DB, all []Proposal, now time.Time) ([]Improvement, error) {
	var out []Improvement
	for _, p := range all {
		if p.Figure == "" || !p.Done() || p.DoneAt.IsZero() || p.DoneAt.After(now) { // an old view of the report: not Done then
			continue
		}
		if len(out) == maxImprovements {
			break
		}
		x := Improvement{Proposal: p, Days: min(28, int(now.Sub(p.DoneAt)/(24*hour)))}
		end := p.DoneAt.Add(Window)
		if p.storedFrom.Equal(p.DoneAt) && !now.Before(end) {
			x.After = p.stored
		} else {
			rep, err := report.Load(ctx, db, p.DoneAt, earlier(end, now))
			if err != nil {
				return nil, err
			}
			x.After = Measure(rep, p.At, p.Figure)
			if !now.Before(end) {
				if _, err := db.Exec(ctx, `UPDATE ao.card_proposals SET after_from=$2, after_num=$3, after_den=$4 WHERE card_id=$1`, p.ID, p.DoneAt, x.After.Num, x.After.Den); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, x)
	}
	return out, nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
