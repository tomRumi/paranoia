package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/screen"
	"agent_orchestrator/pkg/store"
)

// A card's research (PAR-170): the broker writes the question of a card's run into ao.card_research and waits on the row; the app starts the researcher for it here, with the same call,
// workspace rules and screen as a chat's research, and writes the answer, or why there is none, back into the row. Every ending closes the row. The researcher's run has no card: the card
// is named by the row only.

// CardScratchName is the volume of a card: one per card of this instance, never shared with another card or a chat.
func (x *Research) CardScratchName(card int64) string {
	return "ao-scratch-" + unsafe.ReplaceAllString(x.R.Instance, "-") + "-card" + fmt.Sprint(card)
}

// WatchCards starts the questions the broker wrote and ends the research of finished cards, at every notice and every pause, until ctx ends.
func (x *Research) WatchCards(ctx context.Context, pause time.Duration) {
	wake := make(chan struct{}, 1)
	go store.Listen(ctx, x.R.DB, contract.ResearchNotify, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	for {
		if err := x.Cards(ctx); err != nil && ctx.Err() == nil {
			log.Printf("research: cards: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(pause):
		}
	}
}

// Cards ends the research of every card that is Done, then starts every question not started yet, each in its own goroutine (Wait waits for them). While the factory is paused a
// question stays asked.
func (x *Research) Cards(ctx context.Context) error {
	done, err := x.ids(ctx, `SELECT c.id FROM ao.cards c WHERE c.state='done' AND (EXISTS (SELECT 1 FROM ao.card_scratch s WHERE s.card_id=c.id AND s.ended_at IS NULL)
		OR EXISTS (SELECT 1 FROM ao.card_research q WHERE q.card_id=c.id AND q.state IN ('asked','running')))`)
	if err != nil {
		return err
	}
	var errs []error
	for _, card := range done {
		errs = append(errs, x.EndCard(ctx, card, "the card was finished"))
	}
	if store.Paused(ctx, x.R.DB) {
		return errors.Join(errs...)
	}
	asked, err := x.ids(ctx, `UPDATE ao.card_research SET state='running' WHERE state='asked' RETURNING id`)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	bg := context.WithoutCancel(ctx)
	for _, id := range asked {
		x.wg.Add(1)
		go func() { defer x.wg.Done(); x.cardRun(bg, id) }()
	}
	return errors.Join(errs...)
}

// cardRun runs the researcher for one question and writes what came of it into its row.
func (x *Research) cardRun(ctx context.Context, id int64) {
	var card, asker int64
	var question string
	if err := x.R.DB.QueryRow(ctx, `SELECT card_id, run_id, question FROM ao.card_research WHERE id=$1 AND state='running'`, id).Scan(&card, &asker, &question); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			log.Printf("research: question %d cannot be read: %v", id, err)
		}
		return
	}
	volume, err := x.openCard(ctx, card)
	if err != nil {
		x.failed(ctx, id, err.Error())
		return
	}
	t := Turn{Kind: "chat", RunKey: fmt.Sprintf("research:%d:c%d", asker, id), Agent: Researcher, Mode: "ro", ScratchVolume: volume, Message: question}
	runID, _, err := x.R.Insert(ctx, t, func(tx pgx.Tx, run int64) error {
		tag, err := tx.Exec(ctx, `UPDATE ao.card_research SET research_run_id=$2 WHERE id=$1 AND state='running'`, id, run)
		if err == nil && tag.RowsAffected() == 0 {
			err = errors.New("the question was closed before the researcher started")
		}
		return err
	})
	if err != nil {
		x.failed(ctx, id, "the researcher could not be started: "+err.Error())
		return
	}
	o := x.R.Run(ctx, runID, t)
	if o.Status == "running" { // the app is stopping: RecoverCards closes the row at the next start
		return
	}
	x.R.DB.Exec(ctx, `UPDATE ao.card_scratch SET last_used=now() WHERE card_id=$1 AND ended_at IS NULL`, card)
	text := strings.TrimSpace(Text(o.Reply))
	if o.Status != "ok" || text == "" {
		why := o.Reason
		if o.Status == "ok" {
			why = "it ended without an answer"
		}
		x.failed(ctx, id, fmt.Sprintf("the researcher's run R-%d ended %s: %s", runID, o.Status, Text(why)))
		return
	}
	if c, cut := Cut(text, answerMax); cut {
		text = c + "\n[cut: the answer was longer than " + fmt.Sprint(answerMax>>10) + " KB]"
	}
	v := x.screen(ctx, text)
	var outcome, reason *string
	var score *float64
	if v.Outcome != screen.Off {
		o := string(v.Outcome)
		outcome = &o
		if v.Outcome == screen.Unscreened {
			reason = &v.Reason
		} else {
			score = &v.Score
		}
	}
	if err := x.close(ctx, id, `state='answered', answer=$2, screen_outcome=$3, screen_score=$4, screen_reason=$5`, text, outcome, score, reason); err != nil {
		x.failed(ctx, id, "the answer could not be stored: "+err.Error())
	}
}

// close ends an open question's row and wakes its card when it waits for it. A row already closed stays as it is.
func (x *Research) close(ctx context.Context, id int64, set string, args ...any) error {
	tx, err := x.R.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `UPDATE ao.card_research SET `+set+`, closed_at=now() WHERE id=$1 AND state IN ('asked','running')`, append([]any{id}, args...)...); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET due_at=now() WHERE state='waiting_research' AND id=(SELECT card_id FROM ao.card_research WHERE id=$1)`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify('ao', '')`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (x *Research) failed(ctx context.Context, id int64, why string) {
	if err := x.close(ctx, id, `state='failed', why=$2`, Text(why)); err != nil {
		log.Printf("research: question %d has no answer (%s) and could not be closed: %v", id, why, err)
	}
}

// RecoverCards closes, at the app's start, every question the last process left open: its researcher did not survive the restart (Sweep has marked the run lost).
func (x *Research) RecoverCards(ctx context.Context) error {
	open, err := x.ids(ctx, `SELECT id FROM ao.card_research WHERE state IN ('asked','running')`)
	if err != nil {
		return err
	}
	for _, id := range open {
		x.failed(ctx, id, "the app restarted while the research ran")
	}
	return nil
}

// openCard is open for a card: an idle or over-large workspace is deleted and a new one made (a card has no End research button).
func (x *Research) openCard(ctx context.Context, card int64) (string, error) {
	if x.V == nil {
		return "", errors.New("research is not available: this box keeps no workspace for the researcher")
	}
	var last time.Time
	err := x.R.DB.QueryRow(ctx, `SELECT last_used FROM ao.card_scratch WHERE card_id=$1 AND ended_at IS NULL`, card).Scan(&last)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	name := x.CardScratchName(card)
	over := false
	if n, serr := x.V.ScratchBytes(ctx, name); serr == nil {
		over = n > x.setting(ctx, ScratchSetting, DefaultScratch)<<20
	}
	if err == nil && (over || time.Since(last) > x.idle(ctx)) {
		why := "idle"
		if over {
			why = "over the size limit"
		}
		if err := x.endScratch(ctx, card, why); err != nil {
			return "", err
		}
	}
	_, err = x.R.DB.Exec(ctx, `INSERT INTO ao.card_scratch(card_id, volume) VALUES ($1,$2)
		ON CONFLICT (card_id) DO UPDATE SET volume=$2, last_used=now(), ended_at=NULL, ended_why=NULL`, card, name)
	return name, err
}

// EndCard stops the card's running research (its container goes, so the run ends), closes its open questions with why, and deletes its workspace.
func (x *Research) EndCard(ctx context.Context, card int64, why string) error {
	rows, err := x.R.DB.Query(ctx, `SELECT q.id, coalesce(r.container_name,'') FROM ao.card_research q LEFT JOIN ao.runs r ON r.id=q.research_run_id WHERE q.card_id=$1 AND q.state IN ('asked','running')`, card)
	if err != nil {
		return err
	}
	type open struct {
		ID        int64
		Container string
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[open])
	if err != nil {
		return err
	}
	for _, q := range all {
		x.failed(ctx, q.ID, why)
		if q.Container != "" {
			x.R.L.Remove(ctx, q.Container)
		}
	}
	return x.endScratch(ctx, card, why)
}

// endScratch deletes the card's workspace. A volume that cannot be removed leaves the row live, so the janitor tries again.
func (x *Research) endScratch(ctx context.Context, card int64, why string) error {
	if x.V == nil {
		return nil
	}
	var volume string
	if err := x.R.DB.QueryRow(ctx, `SELECT volume FROM ao.card_scratch WHERE card_id=$1 AND ended_at IS NULL`, card).Scan(&volume); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if err := x.V.RemoveScratchVolume(ctx, volume); err != nil {
		return fmt.Errorf("the research workspace of card %d could not be removed: %w", card, err)
	}
	_, err := x.R.DB.Exec(ctx, `UPDATE ao.card_scratch SET ended_at=now(), ended_why=$2 WHERE card_id=$1`, card, why)
	return err
}

func (x *Research) ids(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := x.R.DB.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
