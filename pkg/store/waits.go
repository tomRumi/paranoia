package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Waits is what each card waits for still (PAR-225, "after PAR-N"): the keys of the named cards that are not Done, by the waiting card's id, of one card (card 0: of all
// the project's). It is the one test of whether a card waits: the run, the engine's refusal and every page ask here.
func Waits(ctx context.Context, q Querier, project, card int64) (map[int64][]string, error) {
	rows, err := q.Query(ctx, `SELECT w.card_id, p.prefix||'-'||a.no FROM ao.card_waits w JOIN ao.cards a ON a.id=w.after_id JOIN ao.projects p ON p.id=a.project_id
		WHERE a.state<>'done' AND ($1=0 OR w.project_id=$1) AND ($2=0 OR w.card_id=$2) ORDER BY w.card_id, a.no`, project, card)
	if err != nil {
		return nil, err
	}
	out := map[int64][]string{}
	var id int64
	var key string
	_, err = pgx.ForEachRow(rows, []any{&id, &key}, func() error {
		out[id] = append(out[id], key)
		return nil
	})
	return out, err
}
