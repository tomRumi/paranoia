package engine

// Cards that change the same place in the code do not run side by side (PAR-298). Before the step that writes starts its first run in a placement, the places the card named are
// compared by git with those of every card in work; while the same place is changed by both, the card waits, holds no WIP place, and looks again when another card ends or is parked. A card waits
// only for one that was let through or has written, and one that waits is neither: two never wait for each other. A card that waits for a person is parked: it holds no other back,
// and goes on after the answer without being held itself; what both changed is settled where main is brought in.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// placesRecheck is when a waiting card compares again though nothing woke it.
const placesRecheck = 5 * time.Minute

// parkedStates are the states of a card that waits for a person: the owner's gate, a question, Blocked (a cancelled run too). A gate an agent decides is a run, not one of these.
// Whoever writes one of them calls setAside.
const parkedStates = `'waiting_gate','waiting_owner','blocked'`

func placesLock(tx Tx, project int64) {
	tx.X(`SELECT pg_advisory_xact_lock(727007, $1::int)`, project)
}

func (e *eng) placesState(tx Tx, c *card) (s contract.PlacesState) {
	var raw []byte
	tx.Q1(`SELECT coalesce(places::text, '') FROM ao.cards WHERE id=$1`, []any{c.ID}, &raw)
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil || s.Placement != c.Placement {
		return contract.PlacesState{Placement: c.Placement}
	}
	return s
}

// holdForPlaces says whether the card may not start to write yet: it waits, or the comparison has to be asked for first.
func (e *eng) holdForPlaces(tx Tx, c *card) bool {
	if c.Connector == nil || e.d.Connector == nil || e.d.Branches == nil || e.placesState(tx, c).Passed != "" {
		return false
	}
	var wrote bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.runs WHERE card_id=$1 AND mode='rw' AND starts_with(run_key, $2))`, []any{c.ID, fmt.Sprintf("card:%s:p%d:", c.UID, c.Placement)}, &wrote)
	if wrote {
		return false
	}
	own := e.cardPlaces(tx, c.ID, c.UID, c.Placement, c.WFV)
	others, inWork := e.cardsInWork(tx, c)
	cards := append([]contract.CardPlaces{{Key: c.key(), Places: own}}, others...)
	slug := c.Slug
	c.ask = &call{
		bound: e.connectorBound(tx, c, 1) + gitTime,
		do: func(ctx context.Context) (any, error) {
			code, err := e.codeProfile(ctx, slug)
			if err != nil || !code {
				return nil, err
			}
			if len(own) == 0 {
				return contract.Comparison{}, nil
			}
			return e.d.Branches.Compare(ctx, slug, cards)
		},
		apply: func(x Tx, c *card, res any, err error) error {
			placesLock(x, c.Project)
			if _, now := e.cardsInWork(x, c); now != inWork { // the cards in work changed meanwhile (let through, parked, back): compare again
				x.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, c.ID)
				return nil
			}
			if e.placesState(x, c).Passed != "" { // the owner started it while git compared
				x.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, c.ID)
				return nil
			}
			e.placed(x, c, len(own) > 0, res, err)
			return nil
		},
	}
	return true
}

// placed records what a comparison found: the card waits, or is let through and starts at its next tick.
func (e *eng) placed(x Tx, c *card, known bool, res any, err error) {
	s := e.placesState(x, c)
	s.Waiting = nil
	cmpd, git := res.(contract.Comparison)
	switch {
	case err != nil: // a git that cannot compare holds no card back: the card says it, and the merge finds a conflict as before
		s.Passed, s.Why = contract.PlacesFailed, firstLine(err.Error())
		e.histOnce(x, c, "places.failed", "The places this card changes could not be compared with the cards in work, it starts without that: "+s.Why)
	case !git:
		s.Passed = contract.PlacesNoGit
	case !known:
		s.Passed = contract.PlacesUnknown
	default:
		s.Folders = cmpd.Folders
		var shared string
		x.Q1(`SELECT shared_places FROM ao.projects WHERE id=$1`, []any{c.Project}, &shared)
		for _, w := range cmpd.Clashes {
			if !contract.Shared(shared, w.File) {
				s.Waiting = append(s.Waiting, w)
			}
		}
		if len(s.Waiting) == 0 {
			s.Passed = contract.PlacesCompared
		}
	}
	x.X(`UPDATE ao.cards SET places=$2 WHERE id=$1`, c.ID, mustJSON(s))
	if len(s.Waiting) == 0 {
		x.X(`UPDATE ao.cards SET state='ready', state_detail='', waiting_since=NULL, due_at=now() WHERE id=$1`, c.ID)
		return
	}
	words := "Waits for " + waitWords(s.Waiting)
	if c.WipHeld {
		x.X(`UPDATE ao.cards SET wip_held=false WHERE id=$1`, c.ID)
		c.WipHeld = false
		e.wakeWip(x, c.Project)
	}
	e.wait(x, c, "ready", words, placesRecheck)
	e.histOnce(x, c, "places.waits", words)
}

// waitWords is "PAR-1: both change a, b; PAR-2: both change c", the cards in the order git was given them (the oldest first).
func waitWords(w []contract.Clash) string {
	var cards []string
	files := map[string][]string{}
	for _, x := range w {
		if _, had := files[x.Card]; !had {
			cards = append(cards, x.Card)
		}
		files[x.Card] = append(files[x.Card], x.File)
	}
	for i, k := range cards {
		cards[i] = k + ": both change " + strings.Join(files[k], ", ")
	}
	return strings.Join(cards, "; ")
}

// cardPlaces are the places the card's step before building named in this placement.
func (e *eng) cardPlaces(tx Tx, id int64, uid string, placement int, wfv int64) []contract.Place {
	var raw []byte
	err := tx.QueryRow(tx.ctx, `SELECT result->'places' FROM ao.runs WHERE card_id=$1 AND status='ok' AND starts_with(run_key, $2) AND node_id = ANY($3)
			AND jsonb_typeof(result->'places')='array' AND result->>'verdict'<>'could_not_finish' ORDER BY id DESC LIMIT 1`,
		id, fmt.Sprintf("card:%s:p%d:", uid, placement), e.graphFor(tx.ctx, tx, wfv).PlacesSteps()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		panic(err)
	}
	var in []string
	if json.Unmarshal(raw, &in) != nil {
		return nil
	}
	out, err := contract.ParsePlaces(in) // checked when handed in: what no longer passes is not known
	if err != nil {
		return nil
	}
	return out
}

// cardsInWork are the other cards of the project between building and merge that wait for no person, the oldest first, with their places, and a line that changes when the set does.
func (e *eng) cardsInWork(tx Tx, c *card) ([]contract.CardPlaces, string) {
	rows, err := tx.Query(tx.ctx, `SELECT m.id, m.uid, p.prefix||'-'||m.no, m.placement_seq, m.workflow_version_id FROM ao.cards m JOIN ao.projects p ON p.id=m.project_id
		WHERE m.project_id=$1 AND m.id<>$2 AND m.state NOT IN ('idle','done',`+parkedStates+`) AND m.workflow_version_id IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM ao.effects f WHERE f.card_id=m.id AND f.kind='publish' AND f.status='done' AND starts_with(f.key, 'card:'||m.uid||':p'||m.placement_seq||':'))
			AND ((m.places->>'placement' = m.placement_seq::text AND m.places ? 'passed')
				OR EXISTS (SELECT 1 FROM ao.runs r WHERE r.card_id=m.id AND r.mode='rw' AND starts_with(r.run_key, 'card:'||m.uid||':p'||m.placement_seq||':')))
		ORDER BY m.id`, c.Project, c.ID)
	if err != nil {
		panic(err)
	}
	type in struct {
		id, wfv   int64
		uid, key  string
		placement int
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (m in, err error) {
		return m, r.Scan(&m.id, &m.uid, &m.key, &m.placement, &m.wfv)
	})
	if err != nil {
		panic(err)
	}
	var out []contract.CardPlaces
	var line strings.Builder
	for _, m := range list {
		fmt.Fprintf(&line, "%d:%d ", m.id, m.placement)
		// also one whose places are not known: git compares what its branch changed
		out = append(out, contract.CardPlaces{Key: m.key, Places: e.cardPlaces(tx, m.id, m.uid, m.placement, m.wfv)})
	}
	return out, line.String()
}

// wakePlaces makes the cards that wait for another one compare again: that one was merged, left the work or is parked.
func (e *eng) wakePlaces(tx Tx, project int64) {
	e.wakeCards(tx, `state='ready' AND project_id=$1 AND places ? 'waiting'`, project)
}

// startAnyway is the owner's press on a waiting card. Bound to the cards the page showed.
func (e *eng) startAnyway(tx Tx, c *card, cmd contract.Command, drop2, applied func(string) (contract.Result, error)) (contract.Result, error) {
	placesLock(tx, c.Project)
	s := e.placesState(tx, c)
	if len(s.Waiting) == 0 || c.State != "ready" || (cmd.Placement != 0 && cmd.Placement != c.Placement) {
		return drop2(fmt.Sprintf("%s does not wait for another card any more. Reload the page.", c.key()))
	}
	if cmd.Option != WaitsFor(s.Waiting) {
		return drop2(fmt.Sprintf("%s waits for another card than this page showed. Reload the page.", c.key()))
	}
	e.hist(tx, cmd.By, "gate", "places.anyway", c, 0, "Started anyway, without waiting for "+waitWords(s.Waiting))
	s.Passed, s.Waiting = contract.PlacesOwner, nil
	tx.X(`UPDATE ao.cards SET places=$2, state_detail='', waiting_since=NULL, due_at=now() WHERE id=$1`, c.ID, mustJSON(s))
	return applied("starting")
}

// WaitsFor names the cards waited for, "PAR-1 PAR-2": what the page's button sends back.
func WaitsFor(w []contract.Clash) string {
	var out []string
	for _, x := range w {
		if !slices.Contains(out, x.Card) {
			out = append(out, x.Card)
		}
	}
	return strings.Join(out, " ")
}
