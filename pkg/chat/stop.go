package chat

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
)

// Stop ends what the user's session is doing: the answer being written, the messages waiting behind it and a research still running. Each stopped message gets a line that says who
// stopped it. An answer that finished at the same moment wins: its run is ok, and its line is left to the turn.
func (c *Chats) Stop(ctx context.Context, chatID, by int64) error {
	if err := c.mine(ctx, chatID, by); err != nil {
		return err
	}
	type halted struct {
		id   int64
		name string
	}
	var runs []halted
	err := c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		var who string
		if err := tx.QueryRow(ctx, `SELECT name FROM ao.actors WHERE id=$1`, by).Scan(&who); err != nil {
			return err
		}
		why := "stopped by " + who
		type pending struct {
			msg    int64
			run    *int64
			status string
		}
		rows, err := tx.Query(ctx, `SELECT m.id, m.run_id, coalesce(r.status,'') FROM ao.messages m LEFT JOIN ao.runs r ON r.id=m.run_id
			WHERE m.chat_id=$1 AND m.role='user' AND NOT EXISTS (SELECT 1 FROM ao.messages n WHERE n.reply_to=m.id) ORDER BY m.id`, chatID)
		if err != nil {
			return err
		}
		var ps []pending
		for rows.Next() {
			var p pending
			if err := rows.Scan(&p.msg, &p.run, &p.status); err != nil {
				rows.Close()
				return err
			}
			ps = append(ps, p)
		}
		rows.Close()
		cancel := func(id int64) error {
			name, was, err := cancelRow(ctx, tx, id, why)
			if was {
				runs = append(runs, halted{id, name})
			}
			return err
		}
		for _, p := range ps {
			if p.status == "ok" {
				continue
			}
			if p.run != nil {
				if err := cancel(*p.run); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, run_id, reply_to, created_by, stopped) SELECT id, 'system', $2, $3, $4, agent_id, true FROM ao.chats WHERE id=$1`,
				chatID, "Stopped by "+who+".", p.run, p.msg); err != nil {
				return err
			}
		}
		research, err := liveResearch(ctx, tx, chatID)
		if err != nil {
			return err
		}
		for _, id := range research {
			if err := cancel(id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, h := range runs {
		wg.Add(1)
		go func() { defer wg.Done(); c.R.halt(ctx, h.id, h.name) }()
	}
	wg.Wait()
	return nil
}

func liveResearch(ctx context.Context, tx pgx.Tx, chatID int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT rr.id FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':%' WHERE c.chat_id=$1 AND rr.status IN ('starting','running')`, chatID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
