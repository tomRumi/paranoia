package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

// The deputy-owner acts on the owner's word (a typed chat, Do it: Command.Asked) or by itself (a woken run, a schedule, the next card of the order). What holds for it is read here,
// under the card's row lock, for every command it sends.
func byItself(cmd contract.Command) bool { return cmd.Role == deputyRole && !cmd.Asked }

// deputyRefusal is why the deputy-owner may not touch this card now, or "".
func (e *eng) deputyRefusal(tx Tx, c *card, cmd contract.Command) string {
	// a waiting Decision, of any kind, holds what the deputy-owner does by itself; on the owner's word it is held as any agent is (delegatedRefusal)
	if byItself(cmd) {
		var title string
		err := tx.QueryRow(tx.ctx, `SELECT title FROM ao.decisions WHERE card_id=$1 AND status='waiting' ORDER BY id LIMIT 1`, c.ID).Scan(&title)
		if err == nil {
			return c.key() + " waits for the owner's answer (" + title + "): only the owner moves it on."
		} else if err != pgx.ErrNoRows {
			panic(err)
		}
	}
	var paused, stopped bool
	var why string
	tx.Q1(`SELECT coalesce(bool_or(paused), false), coalesce(bool_or(stopped<>''), false), coalesce(max(stopped), '') FROM ao.project_runs WHERE project_id=$1`, []any{c.Project}, &paused, &stopped, &why)
	if paused {
		return "the owner paused the deputy-owner in this project."
	}
	if !byItself(cmd) {
		return ""
	}
	if stopped {
		return "the deputy-owner stopped in this project (" + why + "): the owner presses Resume."
	}
	var active, ordered bool
	tx.Q1(`SELECT active AND archived_at IS NULL, EXISTS (SELECT 1 FROM ao.cards WHERE project_id=p.id AND run_position IS NOT NULL) FROM ao.projects p WHERE id=$1`, []any{c.Project}, &active, &ordered)
	if !active {
		return "the project is not switched on."
	}
	_, cur := e.currentVersion(tx, c.Project)
	if startStage(cur) == "" {
		return "only the owner starts cards in this project (Who may move what ticks no move out of the Backlog for the deputy-owner)."
	}
	if !ordered {
		return "the owner has put no cards of this project into an order."
	}
	if c.State == "blocked" && ownerStopped(tx, c) {
		return "the owner stopped " + c.key() + ": only the owner takes it up again."
	}
	if c.State == "blocked" && diskStopped(tx, c) {
		return c.key() + " was stopped because its run filled the disk: only the owner takes it up again."
	}
	return ""
}

// startStage is the earliest stage the workflow lets the deputy-owner move a card from the Backlog into, or "".
func startStage(g *graph.Graph) string {
	for _, s := range g.Stages() {
		if !s.Implicit && g.CanMove(deputyRole, g.Implicit["backlog"].Key, s.Key) {
			return s.Key
		}
	}
	return ""
}

// ownerStopped: a Blocked card was cancelled, moved to Blocked or restored by a person, or answered with "stop", and nobody has taken it up since.
func ownerStopped(tx Tx, c *card) bool {
	var stop bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.decisions d WHERE d.card_id=$1 AND d.kind='engine' AND d.status='decided' AND d.chosen='stop'
		AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=$1 AND h.action IN ('card.moved','card.rerun','card.placed') AND h.at>d.decided_at))`, []any{c.ID}, &stop)
	if stop {
		return true
	}
	var action, stage, role string
	err := tx.QueryRow(tx.ctx, `SELECT action, coalesce(after->>'stage',''), coalesce(after->>'role','') FROM ao.history
		WHERE card_id=$1 AND action IN ('run.cancelled','card.moved','card.rerun','restore.asked','card.placed') ORDER BY id DESC LIMIT 1`, c.ID).Scan(&action, &stage, &role)
	if err == pgx.ErrNoRows {
		return false
	} else if err != nil {
		panic(err)
	}
	return action == "run.cancelled" || action == "restore.asked" || action == "card.moved" && stage == "blocked" && role != deputyRole
}

// OwnerStopped says whether the deputy-owner's waker leaves the card alone: the owner stopped it, or its run filled the disk.
func OwnerStopped(ctx context.Context, ptx pgx.Tx, card_ int64) (stop bool, err error) {
	err = guard(func() error {
		tx, c := Tx{ptx, ctx, nil}, &card{ID: card_}
		stop = ownerStopped(tx, c) || diskStopped(tx, c)
		return nil
	})
	return stop, err
}

// freePlaces is the project's Build limit minus the cards that hold a place, the cards on their way to the first stage with a limit (blocked ones and ones at a gate too, in the order
// or not) and the cards in a stage with a limit that are about to take one (not those that wait for a person). With no such stage in a card's workflow, every card in work counts. It locks the project row, so two starts cannot both take the last place.
func (e *eng) freePlaces(tx Tx, project int64) int {
	var limit int
	tx.Q1(`SELECT wip_limit FROM ao.projects WHERE id=$1 FOR UPDATE`, []any{project}, &limit)
	type inWork struct {
		wfv    int64
		stage  string
		held   bool
		parked bool
		choice []byte
	}
	rows, err := tx.Query(tx.ctx, `SELECT coalesce(workflow_version_id,0), coalesce(blocked_from_stage, stage_key, ''), wip_held, state IN (`+parkedStates+`), step_choice FROM ao.cards WHERE project_id=$1 AND state NOT IN ('idle','done')`, project)
	if err != nil {
		panic(err)
	}
	cards, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (w inWork, err error) {
		err = r.Scan(&w.wfv, &w.stage, &w.held, &w.parked, &w.choice)
		return
	})
	if err != nil {
		panic(err)
	}
	for _, w := range cards {
		takes := w.held
		if !takes && w.wfv != 0 {
			g := e.reducedFor(tx.ctx, tx, w.wfv, w.choice)
			takes = beforeLimit(g, w.stage) || limited(g, w.stage) && !w.parked
		}
		if takes {
			limit--
		}
	}
	return limit
}

// beforeLimit: the stage lies before the first one with a limit (or the workflow has no such stage).
func beforeLimit(g *graph.Graph, stage string) bool {
	before := false
	for _, s := range g.Stages() {
		if s.WIP {
			return before
		}
		before = before || s.Key == stage
	}
	return true
}

// NextStart is what the caller that picks the next card (pkg/deputy/runs) asks before it sends a start the engine would refuse: the first stage the project's current workflow lets the
// deputy-owner move a Backlog card into ("" when only the owner starts cards) and the free places.
func NextStart(ctx context.Context, en Engine, ptx pgx.Tx, project int64) (stage string, free int, err error) {
	e, ok := en.(*eng)
	if !ok {
		return "", 0, fmt.Errorf("NextStart needs the tick engine")
	}
	var post after
	tx := Tx{ptx, ctx, &post}
	err = guard(func() error {
		free = e.freePlaces(tx, project)
		_, g := e.currentVersion(tx, project)
		stage = startStage(g)
		return nil
	})
	return stage, free, err
}

// startRefusal holds a start the deputy-owner makes by itself to the owner's order and the free places. The same card twice is refused by the move itself (it is not in the Backlog).
func (e *eng) startRefusal(tx Tx, c *card) string {
	var ordered bool
	tx.Q1(`SELECT run_position IS NOT NULL FROM ao.cards WHERE id=$1`, []any{c.ID}, &ordered)
	if !ordered {
		return c.key() + " is not in the owner's order."
	}
	if e.freePlaces(tx, c.Project) <= 0 {
		return "no place is free for " + c.key() + " (the project's Build limit)."
	}
	// under the project's lock, which a new wait takes too
	waits, err := store.Waits(tx.ctx, tx, c.Project, c.ID)
	if err != nil {
		panic(err)
	}
	if after := waits[c.ID]; len(after) > 0 {
		return c.key() + " waits: it comes after " + strings.Join(after, " and ") + ", which must be Done first."
	}
	return ""
}
