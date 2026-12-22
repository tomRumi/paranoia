package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/naive"
)

// Action is one thing the janitor does to a container, or in a dry run would do.
type Action struct {
	Container string
	Stop      bool   // stop it first, then remove it (an orphan may still be running); false: remove it
	Why       string // in words: the state of its run and card, or that it belongs to no run
}

// Janitor removes containers whose run has ended or whose card is done, blocked or idle (the after-commit work a crash skipped: G3), and stops and removes containers that carry our
// label and belong to no run, with a history row. It never touches a container of a live run. This is the ONE place that rule is written: the engine's loop calls it every
// JanitorEvery, and `ao janitor` calls it by hand; with dry set it returns what it would do and does none of it.
func (e *eng) Janitor(ctx context.Context, dry bool) ([]Action, error) {
	if naive.On("janitor") { // A10: nobody removes what a crash left behind (G3)
		return nil, nil
	}
	acts, err := e.janitorPlan(ctx)
	if err != nil || dry {
		return acts, err
	}
	for _, a := range acts {
		e.janitorDo(ctx, a)
	}
	return acts, nil
}

// janitor is one turn of the loop's sweep: the rule is Janitor's, a failure is recorded for Health.
func (e *eng) janitor(ctx context.Context) {
	if err := guard(func() error { _, err := e.Janitor(ctx, false); return err }); err != nil { // the loop and the timer after a command both end here: a panic ends this pass only (G2)
		e.lastErr.Store("janitor: " + err.Error())
	}
}

// janitorPlan decides, from the launcher's inventory and the runs table, which containers go. It changes nothing.
func (e *eng) janitorPlan(ctx context.Context) ([]Action, error) {
	bctx, bcancel := context.WithTimeout(ctx, e.cfg.TxTimeout)
	inv, err := e.d.Launcher.Inventory(bctx)
	bcancel()
	if err != nil {
		return nil, err
	}
	var acts []Action
	for _, ci := range inv {
		var runStatus, cardState string
		err := e.pool.QueryRow(ctx, `SELECT r.status, c.state FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.container_name=$1`, ci.Name).Scan(&runStatus, &cardState)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) { // the database could not answer: that is not "no such run". Do nothing.
			return nil, err
		}
		if err != nil { // no such run
			// The run row is committed before its container is started, so a container with no run is an orphan. One younger than two step bounds is left for a
			// later sweep anyway: its row may be in a transaction that is not visible yet.
			if ci.Created.IsZero() || time.Since(ci.Created) < 2*e.cfg.TxTimeout+30*time.Second {
				continue
			}
			acts = append(acts, Action{Container: ci.Name, Stop: true, Why: "it carries our label and belongs to no run"})
			continue
		}
		live := runStatus == "starting" || runStatus == "running"
		if !live || cardState == "done" || cardState == "blocked" || cardState == "idle" {
			acts = append(acts, Action{Container: ci.Name, Why: fmt.Sprintf("its run is %s and its card is %s", runStatus, cardState)})
		}
	}
	return acts, nil
}

func (e *eng) janitorDo(ctx context.Context, a Action) {
	if a.Stop {
		e.stopRemove(a.Container)
		e.pool.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'infra','janitor.unknown_container',$2)`, e.sys,
			fmt.Sprintf("stopped and removed container %s: %s", a.Container, a.Why))
		return
	}
	rctx, rcancel := context.WithTimeout(ctx, e.cfg.TxTimeout)
	e.d.Launcher.Remove(rctx, a.Container)
	rcancel()
}
