// Package runs is the deputy-owner running a project from card to card (PAR-136). The owner puts cards into an order; where the project's workflow lets the deputy-owner start a card,
// the next one is started by code whenever a Build place is free. There is no switch: the workflow's "Who may move what" page and its gates decide. What the deputy-owner may do to a
// card is held by the engine (pkg/engine/byitself.go); this package only picks, stops and tells the owner.
package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
)

// Cause is the alert cause of the stops (pkg/domain/settings.AlertCauses).
const Cause = ops.CauseDeputyRuns

const actorName = "deputy-owner"

// Runs picks the next card and holds the stops. It keeps no state of its own: the database holds it, so a restart or a second runner changes nothing.
type Runs struct {
	DB     *pgxpool.Pool
	Engine engine.Engine
	Alerts ops.Alerts
	// Unattended says whether the deputy-owner may run on nobody's turn now; Fire runs one turn of a chat to its end. With either nil nothing is woken.
	Unattended func(ctx context.Context) (bool, error)
	Fire       func(ctx context.Context, chat, by int64, key, text string) error
	inflight   sync.Map // wake id -> true while its turn runs here
	wg         sync.WaitGroup
}

// Card is one card of the owner's order.
type Card struct {
	ID        int64
	Key       string
	Title     string
	State     string
	Placement int
	Criteria  int
	Asking    bool     // a Decision waits on it
	Other     bool     // one that is not its own "Start X next?"
	Waits     []string `db:"-"` // the cards it comes after that are not Done
}

// Ask is something that waits for the owner: a never-alone question or a Decision the deputy-owner filed for a block, or a card still blocked after the owner's answer. Each holds only
// its own card; the last also keeps its place.
type Ask struct {
	Ref   string // stable per ask, part of its alert key
	Card  string
	Title string // of a card that is Yours: why it is blocked
	Yours bool
}

// Says is the ask in words: a question is the card's, a Decision about a block is not.
func (a Ask) Says() string {
	if strings.HasPrefix(a.Ref, "d") {
		return fmt.Sprintf("a Decision about %s waits: %q", a.Card, a.Title)
	}
	return fmt.Sprintf("%s asks %q", a.Card, a.Title)
}

// Asked is the first question or Decision that waits for the owner's answer.
func (s State) Asked() (Ask, bool) {
	for _, a := range s.Asks {
		if !a.Yours {
			return a, true
		}
	}
	return Ask{}, false
}

func (s State) asked(card string) bool {
	for _, a := range s.Asks {
		if !a.Yours && a.Card == card {
			return true
		}
	}
	return false
}

// Yours is the first card left to the owner.
func (s State) Yours() (Ask, bool) {
	for _, a := range s.Asks {
		if a.Yours {
			return a, true
		}
	}
	return Ask{}, false
}

// State is what a project's run is now. Stage "" means only the owner starts cards.
type State struct {
	Project int64
	Slug    string
	Live    bool // switched on, not archived, not the system project
	Stage   string
	Free    int
	Paused  bool
	Stopped string
	stop    int64 // when the current stop began, so each stop has its own alert
	Asks    []Ask
	// where only the owner starts cards: the next card's proposal waits in the Inbox, or the owner answered it without starting and no new one comes yet
	Proposed, Declined bool
	Order              []Card
}

// Running: the deputy-owner runs this project (it may still be paused, stopped or waiting).
func (s State) Running() bool { return s.Live && s.Stage != "" && len(s.Order) > 0 }

// passed says whether a card of the Backlog is not to be started yet: it comes after a card that is not Done, or the owner's answer about it is open. Where only the owner starts
// cards its own open proposal is that start, so it does not pass the card over.
func (s State) passed(c Card) bool {
	return len(c.Waits) > 0 || s.asked(c.Key) || c.Other || c.Asking && s.Stage != ""
}

// Next is the first card of the order that is still in the Backlog and can start.
func (s State) Next() (Card, bool) {
	for _, c := range s.Order {
		if c.State == "idle" && !s.passed(c) {
			return c, true
		}
	}
	return Card{}, false
}

func alertKey(project int64, what string) string {
	return fmt.Sprintf("%s.%d.%s", Cause, project, what)
}

// Read is the project's state now.
func (r *Runs) Read(ctx context.Context, project int64) (State, error) {
	var s State
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) (err error) {
		s, err = r.read(ctx, tx, project)
		return err
	})
	return s, err
}

func (r *Runs) read(ctx context.Context, tx pgx.Tx, project int64) (State, error) {
	s := State{Project: project}
	err := tx.QueryRow(ctx, `SELECT p.slug, p.active AND p.archived_at IS NULL AND p.kind<>'system', coalesce(x.paused,false), coalesce(x.stopped,''), coalesce((extract(epoch FROM x.stopped_at)*1000000)::bigint, 0)
		FROM ao.projects p LEFT JOIN ao.project_runs x ON x.project_id=p.id WHERE p.id=$1`, project).Scan(&s.Slug, &s.Live, &s.Paused, &s.Stopped, &s.stop)
	if err != nil {
		return s, err
	}
	if s.Order, err = order(ctx, tx, project); err != nil {
		return s, err
	}
	if s.Asks, err = asks(ctx, tx, project); err != nil {
		return s, err
	}
	s.Stage, s.Free, err = engine.NextStart(ctx, r.Engine, tx, project)
	var ref contract.Refusal
	if errors.As(err, &ref) {
		return s, nil // no saved workflow version: nobody but the owner starts a card
	} else if err != nil {
		return s, err
	}
	if next, ok := s.Next(); ok && s.Stage == "" {
		s.Proposed, s.Declined, err = proposal(ctx, tx, project, next)
	}
	return s, err
}

func order(ctx context.Context, tx pgx.Tx, project int64) ([]Card, error) {
	rows, err := tx.Query(ctx, `SELECT c.id, p.prefix||'-'||c.no, c.title, c.state, c.placement_seq, (SELECT count(*) FROM ao.card_criteria k WHERE k.card=c.id),
		EXISTS (SELECT 1 FROM ao.decisions d WHERE d.card_id=c.id AND d.status='waiting'),
		EXISTS (SELECT 1 FROM ao.decisions d WHERE d.card_id=c.id AND d.status='waiting' AND NOT EXISTS (SELECT 1 FROM ao.deputy_wakes w WHERE w.decision_id=d.id AND w.kind='prepare'))
		FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.project_id=$1 AND c.run_position IS NOT NULL ORDER BY c.run_position`, project)
	if err != nil {
		return nil, err
	}
	cards, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Card])
	if err != nil {
		return nil, err
	}
	waits, err := store.Waits(ctx, tx, project, 0)
	for i := range cards {
		cards[i].Waits = waits[cards[i].ID]
	}
	return cards, err
}

func asks(ctx context.Context, tx pgx.Tx, project int64) ([]Ask, error) {
	rows, err := tx.Query(ctx, `SELECT 'q'||i.id, p.prefix||'-'||c.no, i.title, false FROM ao.inbox_items i JOIN ao.cards c ON c.id=i.card_id JOIN ao.projects p ON p.id=c.project_id
			WHERE c.project_id=$1 AND i.status='open' AND (i.never_alone<>'' OR EXISTS (SELECT 1 FROM ao.deputy_wakes w WHERE w.event='question:'||i.id AND w.outcome=$2))
		UNION ALL SELECT 'd'||d.id, p.prefix||'-'||c.no, d.title, false FROM ao.deputy_wakes w JOIN ao.decisions d ON d.id=w.decision_id JOIN ao.cards c ON c.id=w.card_id JOIN ao.projects p ON p.id=c.project_id
			WHERE w.project_id=$1 AND w.kind<>'prepare' AND d.status='waiting'
		UNION ALL SELECT 'b'||w.id, p.prefix||'-'||c.no, c.state_detail, true FROM ao.deputy_wakes w JOIN ao.cards c ON c.id=w.card_id JOIN ao.projects p ON p.id=c.project_id
			WHERE w.project_id=$1 AND starts_with(w.event, 'answer:') AND w.outcome=$2 AND c.state='blocked' AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=c.id AND h.action='card.blocked' AND h.at>w.created_at)
		ORDER BY 1`, project, leftToOwner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Ask])
}
