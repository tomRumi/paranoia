package work

// Time in stage and flow time on the card page (R46 item 3), from the card's history (store.StageStays): how long the card has been in its stage now, how long it spent in each
// stage it went through, and its flow time from the first placement to Done (or so far).

import (
	"context"
	"fmt"
	"time"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

type stayVM struct {
	Name, Took string
	Visits     int
	Now        bool
}

// span is a duration in words: "40 s", "12 min", "2 h 10 min", "3 d 4 h".
func span(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours()/24), int(d.Hours())%24)
}

// stageTimes fills the card's In stage, Flow and Stays.
func (w *W) stageTimes(ctx context.Context, cp *cardPage, g *graph.Graph, now time.Time) error {
	all, err := store.CardStageStays(ctx, w.DB, []int64{cp.cardID}, func(int64) *graph.Graph { return g })
	if err != nil {
		return err
	}
	stays := all[cp.cardID]
	at, took := map[string]int{}, []time.Duration{}
	for i, s := range stays {
		to := s.To
		if to.IsZero() {
			to = now
		}
		k, ok := at[s.Stage]
		if !ok {
			k = len(cp.Stays)
			at[s.Stage] = k
			cp.Stays, took = append(cp.Stays, stayVM{Name: s.Name}), append(took, 0)
		}
		cp.Stays[k].Visits++
		took[k] += to.Sub(s.From)
		if i == len(stays)-1 && s.To.IsZero() {
			cp.Stays[k].Now = true
			cp.InStage = s.Name + " for " + span(now.Sub(s.From))
		}
	}
	for i := range cp.Stays {
		cp.Stays[i].Took = span(took[i])
	}
	var placed, done *time.Time
	if err := w.DB.QueryRow(ctx, `SELECT (SELECT min(at) FROM ao.history WHERE card_id=$1 AND action='card.placed'), done_at FROM ao.cards WHERE id=$1`, cp.cardID).Scan(&placed, &done); err != nil {
		return err
	}
	switch {
	case placed != nil && done != nil && !done.Before(*placed):
		cp.Flow = span(done.Sub(*placed)) + " (placed → Done)"
	case placed != nil:
		cp.Flow = span(now.Sub(*placed)) + " so far (placed, not Done yet)"
	}
	return nil
}
