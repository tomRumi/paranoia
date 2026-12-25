package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// FileBlock is the one Decision of a block's event: what stands, and what the deputy-owner tried. A second call returns the first one's id. It closes when the card moves on (migration 0759).
func FileBlock(ctx context.Context, db *pgxpool.Pool, wake int64, title, tried string) (dec int64, err error) {
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var project, card, by int64
		var key, why string
		var run, have *int64
		if err := tx.QueryRow(ctx, `SELECT w.project_id, w.card_id, w.decision_id, w.run_id, p.prefix||'-'||c.no, c.state_detail FROM ao.deputy_wakes w
			JOIN ao.cards c ON c.id=w.card_id JOIN ao.projects p ON p.id=c.project_id WHERE w.id=$1 AND c.state='blocked' FOR UPDATE OF w, c`, wake).
			Scan(&project, &card, &have, &run, &key, &why); errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("the card is no longer blocked: nothing to ask")
		} else if err != nil {
			return err
		}
		if have != nil {
			dec = *have
			return nil
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name=$1`, actorName).Scan(&by); err != nil {
			return err
		}
		if title = strings.TrimSpace(title); title == "" {
			title = key + " is blocked and the deputy-owner could not repair it"
		}
		title = cut(title, 120)
		body := fmt.Sprintf("The card is blocked: %s\n\nWhat the deputy-owner tried: %s", why, strings.TrimSpace(tried))
		if err := tx.QueryRow(ctx, `INSERT INTO ao.decisions(idempotency_key, project_id, card_id, kind, title, why, options, status, raised_by) VALUES ($1,$2,$3,'choice',$4,$5,'[]','waiting',$6) RETURNING id`,
			fmt.Sprintf("deputy-wake:%d", wake), project, card, title, body, by).Scan(&dec); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, from_actor, title, body, options, decision_id) VALUES ($1,'decision',$2,$3,$4,$5,'[]',$6)`,
			fmt.Sprintf("decision:%d", dec), card, by, title, body, dec); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE ao.deputy_wakes SET decision_id=$2 WHERE id=$1`, wake, dec)
		return err
	})
	return dec, err
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
