package runs

// Where only the owner starts cards, the next card is prepared by one unattended turn and put to the owner as one Decision, "Start X next?". Start runs the move as the owner (pkg/engine).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/store"
)

// proposalEvent is the event of a card's proposal ($1 project, $2 card, $3 placement, $4 the deputy-owner): a new one only after the owner starts a card or changes the order.
const proposalEvent = `format('prepare:%s:%s:%s', $2::bigint, $3::int, (SELECT coalesce(max(h.id),0) FROM ao.history h LEFT JOIN ao.cards c ON c.id=h.card_id
	WHERE (h.action='project.order' AND h.project_id=$1) OR (c.project_id=$1 AND h.action='card.moved' AND h.after->>'role'<>$4 AND h.after->>'stage'<>'backlog')))`

// proposal says whether the next card's proposal waits in the Inbox, or was answered without a start and holds.
func proposal(ctx context.Context, tx pgx.Tx, project int64, next Card) (open, declined bool, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(bool_or(d.status='waiting'), false), coalesce(bool_or(d.status='decided' AND d.chosen<>$5 AND w.event=`+proposalEvent+`), false)
		FROM ao.deputy_wakes w JOIN ao.decisions d ON d.id=w.decision_id WHERE w.project_id=$1 AND w.card_id=$2 AND w.kind='prepare'`,
		project, next.ID, next.Placement, actorName, engine.StartLabel).Scan(&open, &declined)
	return open, declined, err
}

// propose keeps the one proposal of a project's next card: it withdraws one that is no longer for the next card, prepares a new one and files its Decision.
func (r *Runs) propose(ctx context.Context, s State) error {
	next, ok := s.Next()
	only := ok && s.Live && s.Stage == ""
	keep := int64(0)
	if only {
		keep = next.ID
	}
	if err := r.withdraw(ctx, s.Project, keep); err != nil {
		return err
	}
	if !only || s.Paused || s.Free <= 0 {
		return nil
	}
	if !next.Asking {
		// one proposal per card and placement, until the owner starts a card or changes the order
		if _, err := r.DB.Exec(ctx, `INSERT INTO ao.deputy_wakes(event, project_id, card_id, kind)
			SELECT `+proposalEvent+`, $1, $2, 'prepare'
			WHERE NOT EXISTS (SELECT 1 FROM ao.deputy_wakes WHERE card_id=$2 AND kind='prepare' AND outcome='') ON CONFLICT (event) DO NOTHING`,
			s.Project, next.ID, next.Placement, actorName); err != nil {
			return err
		}
	}
	var w wakeRow
	err := r.DB.QueryRow(ctx, `SELECT id, event, kind, $2::text, attempts, chat_id, card_id, decision_id FROM ao.deputy_wakes WHERE card_id=$1 AND kind='prepare' AND outcome='' AND event LIKE 'prepare:%'`,
		next.ID, next.Key).Scan(&w.ID, &w.Event, &w.Kind, &w.Key, &w.Attempts, &w.Chat, &w.Card, &w.Decision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return r.prepare(ctx, s, w)
}

// prepare waits for the turn of an open proposal, starts it, or files the Decision: without unattended runs there is no turn.
func (r *Runs) prepare(ctx context.Context, s State, w wakeRow) error {
	if _, busy := r.inflight.Load(w.ID); busy || store.Paused(ctx, r.DB) {
		return nil // a pause is not "not allowed": nothing is put to the owner for it
	}
	allowed := false
	if r.Fire != nil && r.Unattended != nil {
		var err error
		if allowed, err = r.Unattended(ctx); err != nil {
			return err
		}
	}
	status, limited := "", false
	if w.Chat != nil {
		err := r.DB.QueryRow(ctx, `SELECT status, coalesce(exit_code,0)=12 FROM ao.runs WHERE chat_id=$1 ORDER BY id DESC LIMIT 1`, *w.Chat).Scan(&status, &limited)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	switch {
	case status == "starting" || status == "running":
		return nil
	case allowed && (limited || (status == "" || status == "lost") && w.Attempts < wakeTries): // the model's limit: as in follow
		return r.fire(ctx, s, w)
	}
	note := "The deputy-owner's triage is in the card's comments."
	if status != "ok" {
		note = "The deputy-owner did not prepare it: its run could not be carried out."
		if !allowed {
			note = "The deputy-owner did not prepare it: unattended runs are not allowed."
		}
	}
	if err := r.FileStart(ctx, w.ID, note); err != nil {
		return err
	}
	_, err := r.outcome(ctx, w.ID, "proposed")
	return err
}

// withdraw takes back the proposals of the order for any card but keep (0: all of them): the order changed, or the workflow now lets the deputy-owner start cards.
func (r *Runs) withdraw(ctx context.Context, project, keep int64) error {
	return takeBack(ctx, r.DB, "no longer the next card", `project_id=$2 AND kind='prepare' AND event LIKE 'prepare:%' AND card_id<>$3`, project, keep)
}

// takeBack takes back the proposals `which` selects: an open Decision is superseded and its Inbox item closed with `answer`.
func takeBack(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, answer, which string, args ...any) error {
	_, err := q.Exec(ctx, `WITH w AS (UPDATE ao.deputy_wakes SET outcome=CASE WHEN outcome='' THEN 'withdrawn' ELSE outcome END,
			-- a proposal taken back unanswered frees its event, so the card is proposed again
			event=CASE WHEN outcome='' OR EXISTS (SELECT 1 FROM ao.decisions o WHERE o.id=decision_id AND o.status='waiting') THEN event||':withdrawn:'||id ELSE event END
			WHERE `+which+` RETURNING decision_id),
		d AS (UPDATE ao.decisions SET status='superseded' WHERE status='waiting' AND id IN (SELECT decision_id FROM w) RETURNING id)
		UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer=$1 WHERE status='open' AND decision_id IN (SELECT id FROM d)`, append([]any{answer}, args...)...)
	return err
}

// FileStart is the one Decision of a proposal. It closes by itself when the card is started another way (migration 0759).
func (r *Runs) FileStart(ctx context.Context, wake int64, note string) error {
	return pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		var project, card, by int64
		var key, title string
		var criteria int
		var have *int64
		err := tx.QueryRow(ctx, `SELECT w.project_id, w.card_id, w.decision_id, p.prefix||'-'||c.no, c.title, (SELECT count(*) FROM ao.card_criteria k WHERE k.card=c.id)
			FROM ao.deputy_wakes w JOIN ao.cards c ON c.id=w.card_id JOIN ao.projects p ON p.id=c.project_id WHERE w.id=$1 AND w.outcome<>'withdrawn' AND c.state='idle' AND c.backlog_list<>'closed' FOR UPDATE OF w, c`, wake).
			Scan(&project, &card, &have, &key, &title, &criteria)
		if errors.Is(err, pgx.ErrNoRows) || have != nil {
			return nil // the card left the Backlog or was closed, or it is asked already
		} else if err != nil {
			return err
		}
		// read after the card's lock, which a new wait takes: none is filed for a card that waits
		if waits, err := store.Waits(ctx, tx, project, card); err != nil || len(waits) > 0 {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name=$1`, actorName).Scan(&by); err != nil {
			return err
		}
		body := fmt.Sprintf("Only the owner starts cards in this project. Next: %s %q.\n\nAcceptance criteria: %d.", key, title, criteria)
		if criteria == 0 {
			body = fmt.Sprintf("Only the owner starts cards in this project. Next: %s %q.\n\nIt has no acceptance criteria: add them on the card page before you press Start.", key, title)
		}
		if note != "" {
			body += " " + note
		}
		head := "Start " + key + " next?"
		options, err := json.Marshal(decision.Decision{What: head, Why: "a place is free", Options: []decision.Option{
			{Label: engine.StartLabel, Consequence: "The card moves out of the Backlog, as your move."},
			{Label: "Not now", Consequence: "The card stays. No new proposal until you start a card or change the order."},
		}})
		if err != nil {
			return err
		}
		var dec int64
		if err := tx.QueryRow(ctx, `INSERT INTO ao.decisions(idempotency_key, project_id, card_id, kind, title, why, options, status, raised_by) VALUES ($1,$2,$3,'choice',$4,$5,$6,'waiting',$7) RETURNING id`,
			fmt.Sprintf("deputy-wake:%d", wake), project, card, head, body, options, by).Scan(&dec); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, from_actor, title, body, options, decision_id) VALUES ($1,'decision',$2,$3,$4,$5,$6,$7)`,
			fmt.Sprintf("decision:%d", dec), card, by, head, body, options, dec); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.deputy_wakes SET decision_id=$2 WHERE id=$1`, wake, dec); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('ao','')`)
		return err
	})
}

// Propose is the deputy-owner's proposal in a turn the owner typed: the same Decision, for any Backlog card, with or without an order. It returns the Inbox item.
func (r *Runs) Propose(ctx context.Context, key string, run int64) (item int64, err error) {
	var project, card, wake int64
	var state string
	var live, closed bool
	err = r.DB.QueryRow(ctx, `SELECT p.id, c.id, c.state, p.active AND p.archived_at IS NULL AND p.kind<>'system', c.backlog_list='closed' FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key).
		Scan(&project, &card, &state, &live, &closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, contract.Refuse(404, "there is no card %s", key)
	} else if err != nil {
		return 0, err
	}
	if closed {
		return 0, contract.Refuse(409, "%s is closed. Reopen it first.", key)
	}
	if !live || state != "idle" {
		return 0, contract.Refuse(409, "%s cannot be started: it is not in the Backlog of a project that is switched on", key)
	}
	waits, err := store.Waits(ctx, r.DB, project, card)
	if err != nil {
		return 0, err
	}
	if after := waits[card]; len(after) > 0 {
		return 0, contract.Refuse(409, "%s cannot be proposed yet: it comes after %s, which must be Done first", key, strings.Join(after, " and "))
	}
	const open = `SELECT coalesce(i.id,0), d.title, EXISTS (SELECT 1 FROM ao.deputy_wakes w WHERE w.decision_id=d.id AND w.kind='prepare') FROM ao.decisions d
		LEFT JOIN ao.inbox_items i ON i.decision_id=d.id AND i.status='open' WHERE d.card_id=$1 AND d.status='waiting' ORDER BY d.id LIMIT 1`
	var title string
	var start bool
	switch err = r.DB.QueryRow(ctx, open, card).Scan(&item, &title, &start); {
	case err == nil && start:
		return item, nil
	case err == nil:
		return 0, contract.Refuse(409, "%s waits for the owner's answer already (%s)", key, strings.TrimSpace(title))
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, err
	}
	if err := r.DB.QueryRow(ctx, `INSERT INTO ao.deputy_wakes(event, project_id, card_id, kind, chat_id, outcome) VALUES ($1,$2,$3,'prepare',(SELECT chat_id FROM ao.runs WHERE id=$4),'proposed') RETURNING id`,
		fmt.Sprintf("ask:%d:%d:%d", run, card, time.Now().UnixNano()), project, card, run).Scan(&wake); err != nil {
		return 0, err
	}
	if err := r.FileStart(ctx, wake, ""); err != nil {
		return 0, err
	}
	err = r.DB.QueryRow(ctx, open, card).Scan(&item, &title, &start)
	return item, err
}
