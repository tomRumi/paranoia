package store

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// Notifier writes the rows that tell people (Inbox items, Decisions, alerts) inside the caller's transaction.
// Every row has a unique key: writing it twice is a no-op, so a retried transition leaves one row.
type Notifier struct{}

func nz(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func jsonOr(b json.RawMessage, def string) []byte {
	if len(b) == 0 {
		return []byte(def)
	}
	return b
}

// Inbox creates an item, or returns the id of the one with this key.
func (Notifier) Inbox(ctx context.Context, tx pgx.Tx, it contract.InboxItem) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,run_id,gate_node_id,from_actor,title,sub,body,options,decision_id)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$9,$10,$11) ON CONFLICT (idempotency_key) DO UPDATE SET idempotency_key=EXCLUDED.idempotency_key RETURNING id`,
		it.Key, it.Kind, nz(it.Card), nz(it.Run), it.GateNode, int64(it.From), it.Title, it.Sub, it.Body, jsonOr(it.Options, "[]"), nz(it.DecisionID)).Scan(&id)
	return id, err
}

// Decision creates a Decision row, or returns the id of the one with this key.
func (Notifier) Decision(ctx context.Context, tx pgx.Tx, d contract.DecisionRec) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,run_id,kind,title,why,options,chosen,status,raised_by,decided_by,gate_node_id,placement,round,decided_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,''),$10,$11,$12,NULLIF($13,''),$14,$15, CASE WHEN $10 IN ('decided','rejected') THEN now() END)
		ON CONFLICT (idempotency_key) DO UPDATE SET idempotency_key=EXCLUDED.idempotency_key RETURNING id`,
		d.Key, nz(d.Project), nz(d.Card), nz(d.Run), d.Kind, d.Title, d.Why, jsonOr(d.Options, "[]"), d.Chosen, d.Status, int64(d.RaisedBy), nz(int64(d.DecidedBy)), d.GateNode, d.Placement, d.Round).Scan(&id)
	return id, err
}

// Alert records an alert as a history row (the notifier that reaches a phone lands in Inc 1).
func (Notifier) Alert(ctx context.Context, tx pgx.Tx, a contract.Alert) error {
	_, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,card_id,summary) VALUES ((SELECT id FROM ao.actors WHERE name='system' AND kind='system'),'infra',$1,$2,$3)`, "alert."+a.Code, nz(a.Card), a.Level+": "+a.Text)
	return err
}

// ResolveInbox closes the item with this key, recording the answer.
func (Notifier) ResolveInbox(ctx context.Context, tx pgx.Tx, key, answer string) error {
	_, err := tx.Exec(ctx, `UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer=$2 WHERE idempotency_key=$1 AND status='open'`, key, answer)
	return err
}
