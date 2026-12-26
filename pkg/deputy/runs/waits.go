package runs

// "after PAR-N" (PAR-225): a card of the Backlog comes after other cards of its project. The deputy-owner does not start it by itself before each of them is Done (Next, and the
// engine's refusal). The wait is the card's own, not the order's; migration 0761 drops it when the card leaves the Backlog or is closed.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
)

// SetWaitOf sets (or with remove takes away) "card comes after after", both cards of the project named by its slug. A refusal changes nothing.
func (r *Runs) SetWaitOf(ctx context.Context, slug, card, after string, remove bool, by contract.ActorID) error {
	var id int64
	if err := r.DB.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1 AND archived_at IS NULL`, slug).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
		return contract.Refuse(404, "there is no project %s", slug)
	} else if err != nil {
		return err
	}
	return r.SetWait(ctx, id, card, after, remove, by)
}

type waitEnd struct {
	id, project int64
	state, list string
	parent      *int64
}

// SetWait is SetWaitOf of a project's id. It locks the two cards and then the project, the order the engine takes them in.
func (r *Runs) SetWait(ctx context.Context, project int64, card, after string, remove bool, by contract.ActorID) error {
	card, after = strings.ToUpper(strings.TrimSpace(card)), strings.ToUpper(strings.TrimSpace(after))
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no IN ($1,$2) ORDER BY c.id FOR UPDATE OF c`, card, after); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM ao.projects WHERE id=$1 FOR UPDATE`, project); err != nil {
			return err
		}
		var ends [2]waitEnd
		for i, key := range []string{card, after} {
			e := &ends[i]
			err := tx.QueryRow(ctx, `SELECT c.id, c.project_id, c.state, c.backlog_list, c.parent_card_id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key).
				Scan(&e.id, &e.project, &e.state, &e.list, &e.parent)
			if errors.Is(err, pgx.ErrNoRows) {
				return contract.Refuse(404, "there is no card %s", key)
			} else if err != nil {
				return err
			}
			if e.project != project {
				return contract.Refuse(409, "%s is not a card of this project", key)
			}
		}
		if remove {
			return removeWait(ctx, tx, project, ends[0].id, ends[1].id, card, after, by)
		}
		return setWait(ctx, tx, project, ends[0], ends[1], card, after, by)
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == deadlock {
		return contract.Refuse(409, "the order or the card was being changed at the same moment, so nothing changed. Try again")
	}
	return err
}

const deadlock = "40P01"

func setWait(ctx context.Context, tx pgx.Tx, project int64, c, a waitEnd, card, after string, by contract.ActorID) error {
	switch {
	case c.id == a.id:
		return contract.Refuse(409, "%s cannot wait for itself", card)
	case c.list == "closed":
		return contract.Refuse(409, "%s is closed, so it cannot wait", card)
	case c.state != "idle":
		return contract.Refuse(409, "%s is not in the Backlog: only a card in the Backlog can wait", card)
	case c.parent != nil:
		return contract.Refuse(409, "%s is a subtask, which its parent starts, so it cannot wait", card)
	case a.state == "done":
		return contract.Refuse(409, "%s is Done already: there is nothing to wait for", after)
	case a.list == "closed":
		return contract.Refuse(409, "%s is closed, so it never gets Done", after)
	}
	// A circle: the named card cannot get Done before the waiting one has started. A card's Done needs its own start and its subtasks' Done; its start needs the Done of what it
	// waits for and, for a subtask, its parent's start.
	var circle bool
	if err := tx.QueryRow(ctx, `WITH RECURSIVE n(id, done) AS (
			SELECT $1::bigint, true
			UNION
			SELECT e.id, e.done FROM n CROSS JOIN LATERAL (
				SELECT n.id, false WHERE n.done
				UNION ALL SELECT s.id, true FROM ao.cards s WHERE n.done AND s.parent_card_id=n.id AND s.backlog_list<>'closed'
				UNION ALL SELECT w.after_id, true FROM ao.card_waits w WHERE NOT n.done AND w.card_id=n.id
				UNION ALL SELECT s.parent_card_id, false FROM ao.cards s WHERE NOT n.done AND s.id=n.id AND s.parent_card_id IS NOT NULL
			) e(id, done))
		SELECT EXISTS (SELECT 1 FROM n WHERE id=$2 AND NOT done)`, a.id, c.id).Scan(&circle); err != nil {
		return err
	}
	if circle {
		return contract.Refuse(409, "that would be a circle: %s cannot get Done before %s has started (directly, through other waits or through subtasks), so neither would ever start", after, card)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO ao.card_waits(card_id, after_id, project_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, c.id, a.id, project)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if err := takeBack(ctx, tx, "the card now comes after "+after, `card_id=$2 AND kind='prepare' AND (outcome='' OR EXISTS (SELECT 1 FROM ao.decisions o WHERE o.id=decision_id AND o.status='waiting'))`, c.id); err != nil {
		return err
	}
	return recordWait(ctx, tx, project, c.id, by, "card.wait", fmt.Sprintf("%s now comes after %s: the deputy-owner does not start it before %s is Done", card, after, after))
}

func removeWait(ctx context.Context, tx pgx.Tx, project, card, after int64, key, afterKey string, by contract.ActorID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM ao.card_waits WHERE card_id=$1 AND after_id=$2`, card, after)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(409, "%s does not wait for %s", key, afterKey)
	}
	return recordWait(ctx, tx, project, card, by, "card.unwait", fmt.Sprintf("%s no longer comes after %s", key, afterKey))
}

func recordWait(ctx context.Context, tx pgx.Tx, project, card int64, by contract.ActorID, action, summary string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card',$2,$3,$4,$5)`, int64(by), action, project, card, summary); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_notify('ao','')`)
	return err
}

// endless adds to want one alert for each wait of a card in the order that cannot end by itself: the named card is closed, or it lies in the Backlog, is not in the order and
// is no subtask of a card that is in the order or in work. The key says which of the two, as an open alert keeps its words.
func (r *Runs) endless(ctx context.Context, s State, want map[string]string) error {
	rows, err := r.DB.Query(ctx, `SELECT c.id, a.id, p.prefix||'-'||c.no, p.prefix||'-'||a.no, a.backlog_list='closed' FROM ao.card_waits w
		JOIN ao.cards c ON c.id=w.card_id JOIN ao.cards a ON a.id=w.after_id JOIN ao.projects p ON p.id=w.project_id LEFT JOIN ao.cards f ON f.id=a.parent_card_id
		WHERE w.project_id=$1 AND c.state='idle' AND c.run_position IS NOT NULL AND a.state<>'done'
			AND (a.backlog_list='closed' OR a.state='idle' AND a.run_position IS NULL AND (f.id IS NULL OR f.state='done' OR f.state='idle' AND f.run_position IS NULL))`, s.Project)
	if err != nil {
		return err
	}
	type end struct {
		card, after int64
		key, named  string
		closed      bool
	}
	var ends []end
	var e end
	if _, err := pgx.ForEachRow(rows, []any{&e.card, &e.after, &e.key, &e.named, &e.closed}, func() error {
		ends = append(ends, e)
		return nil
	}); err != nil {
		return err
	}
	for _, e := range ends {
		why := "it is in the Backlog and not in the order. Put it into the order or start it, or remove the wait in the order box on the project page."
		reason := "out"
		if e.closed {
			reason = "closed"
			how := "closed"
			list, err := store.ClosedCards(ctx, r.DB, s.Slug, e.named)
			if err != nil {
				return err
			}
			if len(list) == 1 {
				how = "closed (" + list[0].Words() + ")"
			}
			why = "it is " + how + ", which is not Done. Remove the wait in the order box on the project page."
		}
		want[alertKey(s.Project, fmt.Sprintf("wait.%d.%d.%s", e.card, e.after, reason))] = fmt.Sprintf("In %s %s waits for %s, and %s cannot get Done by itself: %s", s.Slug, e.key, e.named, e.named, why)
	}
	return nil
}
