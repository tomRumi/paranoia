package store

import (
	"context"

	"agent_orchestrator/pkg/domain/integrations"
)

type historyRepo repos

// Record appends e to ao.history.
func (h historyRepo) Record(ctx context.Context, e integrations.HistoryEntry) error {
	w, err := repos(h).writer()
	if err != nil {
		return err
	}
	if err := e.Validate(); err != nil {
		return err
	}
	_, err = w.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary,project_id,link,before,after) VALUES ($1,$2,$3,$4,$5,nullif($6,''),$7::jsonb,$8::jsonb)`,
		e.Actor, e.Kind, e.Action, e.Summary, e.ProjectID, e.Link, jsonArg(e.Before), jsonArg(e.After))
	return err
}

// Recent is the newest n rows of ao.history, newest first.
func (h historyRepo) Recent(ctx context.Context, n int) ([]integrations.HistoryEntry, error) {
	rows, err := h.q.Query(ctx, `SELECT id, actor_id, kind, action, summary, project_id, coalesce(link,''), before, after FROM ao.history ORDER BY id DESC LIMIT $1`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.HistoryEntry
	for rows.Next() {
		var e integrations.HistoryEntry
		var before, after []byte
		if err := rows.Scan(&e.ID, &e.Actor, &e.Kind, &e.Action, &e.Summary, &e.ProjectID, &e.Link, &before, &after); err != nil {
			return nil, err
		}
		e.Before, e.After = before, after
		out = append(out, e)
	}
	return out, rows.Err()
}

// jsonArg is a JSON value as a query argument: SQL NULL for none.
func jsonArg(v []byte) any {
	if v == nil {
		return nil
	}
	return string(v)
}
