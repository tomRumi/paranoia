package engine

import (
	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// A card that waits for the researcher (PAR-170): its agent asked, ended its turn without a result and holds no place. The app closes the question's row (answer or reason) and makes
// the card due; the card is then ready at the node that asked, and the new run is told in delta.md. The tick is also the backstop for a row nobody closes.

const (
	researchWait  = "waiting for the researcher" // the reason of a run that parked for research; endRun reads it for the stop reason
	researchPoll  = "30 seconds"
	researchStale = "15 minutes" // a question the app never started, or whose researcher's run ended without its row being closed
)

// hasResearch: the run's agent at this step has a question that is still open, or whose outcome no run has been given. Only an exit 0 with no result turns it into a park.
func (e *eng) hasResearch(tx Tx, r *liveRun, st contract.ContainerState, asked error) bool {
	if asked != nil || !st.Exists || st.Status != "exited" || st.ExitCode != 0 {
		return false
	}
	var has bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.runs me JOIN ao.runs a ON a.card_id=me.card_id AND a.agent_id=me.agent_id AND a.node_id IS NOT DISTINCT FROM me.node_id
		JOIN ao.card_research q ON q.run_id=a.id WHERE me.id=$1 AND (q.state IN ('asked','running') OR q.given_run_id IS NULL))`, []any{r.ID}, &has)
	return has
}

// parkResearch holds the card until the research is closed. One already closed wakes it at the next tick.
func (e *eng) parkResearch(tx Tx, c *card, r *liveRun) {
	var question string
	tx.Q1(`SELECT coalesce((SELECT q.question FROM ao.card_research q WHERE q.card_id=$1 ORDER BY q.id DESC LIMIT 1), '')`, []any{c.ID}, &question)
	tx.X(`UPDATE ao.cards SET state='waiting_research', state_detail='Waits for the researcher', waiting_since=coalesce(waiting_since, now()), due_at=now() WHERE id=$1`, c.ID)
	e.hist(tx, 0, "run", "run.parked", c, r.ID, "waits for the researcher: "+question)
}

// researchTick wakes a waiting card once no question of it is open, after closing the ones nobody will close.
func (e *eng) researchTick(tx Tx, c *card) {
	e.closeLostResearch(tx, c)
	var open bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.card_research WHERE card_id=$1 AND state IN ('asked','running'))`, []any{c.ID}, &open)
	if open {
		tx.X(`UPDATE ao.cards SET due_at=now()+$2::interval WHERE id=$1`, c.ID, researchPoll)
		return
	}
	tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
	e.hist(tx, 0, "card", "card.researched", c, 0, "the research has ended: the step goes on")
}

// closeLostResearch closes the card's research questions nobody will close.
func (e *eng) closeLostResearch(tx Tx, c *card) {
	rows, err := tx.Query(tx.ctx, `UPDATE ao.card_research q SET state='failed', closed_at=now(), why='nothing came of it: the research was lost and the engine closed it'
		WHERE q.card_id=$1 AND q.state IN ('asked','running') AND (
			(q.research_run_id IS NULL AND q.created_at < now()-$2::interval)
			OR EXISTS (SELECT 1 FROM ao.runs r WHERE r.id=q.research_run_id AND r.ended_at < now()-$2::interval)
			OR extract(epoch FROM now()-q.created_at) > $3::bigint) -- as an age: now() minus a huge horizon is out of the timestamp range
		RETURNING id`, c.ID, researchStale, (setting(tx, "run_horizon_hours", 6)+1)*3600)
	if err != nil {
		panic(err)
	}
	if _, err := pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		panic(err)
	}
}
