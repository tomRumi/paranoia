package store

// Time in stage (R46 item 3), from the card's history and nothing else: no table records stages over time, the history rows of the moves do. Every card row the engine writes
// carries the card's stage key in after.stage (pkg/engine card.go hist; a hand move's card.moved, histMove, the stage it went to), so a stay is read from that field, never from the
// wording of a summary. A row from before the field (an older release) says no stage and is skipped.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// StageEvent is one history row that may change a card's stage.
type StageEvent struct {
	Action, Stage string // Stage: after.stage, the card's stage key when the row was written
	At            time.Time
}

// StageStay is one stay of a card in a stage: from when it entered to when it left (To zero: it is there now).
type StageStay struct {
	Stage, Name string
	From, To    time.Time
}

// StageEventsSQL selects the stage events of cards ($1: the card ids), oldest first per card: card id, action, after.stage, at.
const StageEventsSQL = `SELECT card_id, action, coalesce(after->>'stage',''), at FROM ao.history
	WHERE card_id = ANY($1) AND action IN ('card.placed','card.enter','card.moved','card.backlog','card.done') ORDER BY card_id, id`

// StageStays turns a card's stage events (oldest first) into its stays; the workflow graph names the stages.
func StageStays(g *graph.Graph, evs []StageEvent) []StageStay {
	names := map[string]string{}
	for _, s := range g.Stages() {
		names[s.Key] = s.Name
	}
	var out []StageStay
	for _, e := range evs {
		st := e.Stage
		if st == "" || (len(out) > 0 && out[len(out)-1].Stage == st) {
			continue
		}
		if len(out) > 0 {
			out[len(out)-1].To = e.At
		}
		name := names[st]
		if name == "" {
			name = st
		}
		out = append(out, StageStay{Stage: st, Name: name, From: e.At})
	}
	return out
}

// CardStageStays reads the stays of each card from its history, by the graph of its workflow version (ids: cards; graph: the graph of a card). A card with no graph has no stays.
func CardStageStays(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, ids []int64, graphOf func(card int64) *graph.Graph) (map[int64][]StageStay, error) {
	rows, err := q.Query(ctx, StageEventsSQL, ids)
	if err != nil {
		return nil, err
	}
	evs := map[int64][]StageEvent{}
	for rows.Next() {
		var id int64
		var e StageEvent
		if err := rows.Scan(&id, &e.Action, &e.Stage, &e.At); err != nil {
			rows.Close()
			return nil, err
		}
		evs[id] = append(evs[id], e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[int64][]StageStay{}
	for id, e := range evs {
		if g := graphOf(id); g != nil {
			out[id] = StageStays(g, e)
		}
	}
	return out, nil
}
