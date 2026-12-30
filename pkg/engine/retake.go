package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// A run whose agent finished and whose work could not be taken back is not repeated: the take-back alone is asked again, and the stored result goes on.

// notTakenBack is the reason of a run that failed at the take-back and not by the agent's doing.
const notTakenBack = "work not taken back"

// accepted says whether a run's ending would move the card on: exit 0 with a verdict that is not "could not finish".
func accepted(code int, result json.RawMessage) bool {
	var res reported
	return code == 0 && json.Unmarshal(result, &res) == nil && res.Verdict != "" && res.Verdict != graph.CouldNotFinish
}

// unfit says whether asking for the take-back again cannot help: the agent left the work wrong, its copy is gone, or the card's branch moved on.
func unfit(err error) bool {
	var af interface{ AgentFault() bool }
	var uf interface{ Unfit() bool }
	return errors.As(err, &af) && af.AgentFault() || errors.As(err, &uf) && uf.Unfit()
}

// takeBackWords is what the card says when a take-back failed: the cause, and what Re-run will do.
func takeBackWords(err error, accepted, asked bool) string {
	why := "The agent's work could not be taken back into the project's repository"
	if errors.Is(err, context.DeadlineExceeded) {
		why += " in time."
	} else {
		why += ": " + strings.TrimSuffix(err.Error(), ".") + "."
	}
	switch {
	case asked: // blocking the card withdraws the question, so the run cannot be parked on it later
		return why + " The run had asked you a question: Re-run starts the agent again, and it asks again if it still needs the answer."
	case !accepted:
		return why + " The run has no result to go on with: Re-run starts the agent again."
	case unfit(err):
		return why + " Re-run tries once more and, if the work still cannot be taken as it is, starts the agent again and tells it why. If newer commits conflict with the agent's work, the card stops and names the files."
	}
	return why + " The work is still in the agent's own copy. Fix the cause, then Re-run: the work is taken back again and the card goes on with the result the agent submitted; no agent starts. " +
		"If the work then cannot be taken as it is, the agent runs again and is told why."
}

// retake asks for the take-back of the card's newest run again, when that run is this node's (this placement and round), failed only there, asked the owner nothing and has an accepted
// result. true: it was asked (the call runs outside the transaction), and no run is started now.
func (e *eng) retake(tx Tx, c *card, g *graph.Graph, n *graph.Node) bool {
	if g.ChecksStepOf(n.ID) != nil { // a check only reads: there is no work of its to take back
		return false
	}
	var r liveRun
	var code int
	var result []byte
	var stop string
	err := tx.QueryRow(tx.ctx, `SELECT q.id, q.container_name, q.kind, a.name, q.exit_code, q.result, coalesce(q.stop_reason,'') FROM (SELECT * FROM ao.runs WHERE card_id=$1 ORDER BY id DESC LIMIT 1) q JOIN ao.agents a ON a.id=q.agent_id
		WHERE q.status='failed' AND q.reason=$2 AND q.node_id=$3 AND starts_with(q.run_key,$4) AND q.exit_code IS NOT NULL AND q.result IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.run_id=q.id AND h.action='run.takeback_dropped')
		AND NOT EXISTS (SELECT 1 FROM ao.inbox_items i WHERE i.run_id=q.id AND i.kind='question')`,
		c.ID, notTakenBack, n.ID, fmt.Sprintf("card:%s:p%d:%s:g%d:a", c.UID, c.Placement, n.ID, c.totalRounds())).Scan(&r.ID, &r.Name, &r.Kind, &r.Agent, &code, &result, &stop)
	if err == pgx.ErrNoRows {
		return false
	} else if err != nil {
		panic(err)
	}
	if report, _ := json.Marshal(map[string]string{"stop_reason": stop}); resultStands(code, report) { // as classify reads it
		code = 0
	}
	if !accepted(code, result) {
		return false
	}
	tx.X(`UPDATE ao.cards SET state_detail='Taking the work back', waiting_since=NULL WHERE id=$1`, c.ID)
	c.ask = &call{
		do: func(ctx context.Context) (any, error) {
			l := look{st: contract.ContainerState{Exists: true, Status: "exited", ExitCode: code, Result: result}, at: time.Now()}
			if l.tookBack = e.d.Launcher.TakeWorkBack(ctx, r.Name); l.tookBack != nil && ctx.Err() != nil {
				l.tookBack = fmt.Errorf("%w (%v)", ctx.Err(), l.tookBack)
			}
			return l, nil
		},
		apply: func(x Tx, c *card, res any, err error) error {
			if err != nil {
				return err
			}
			l := res.(look)
			if l.tookBack != nil && unfit(l.tookBack) {
				e.hist(x, 0, "run", "run.takeback_dropped", c, r.ID, fmt.Sprintf("the agent runs again, because the work of R-%d cannot be taken as it is: %v", r.ID, l.tookBack))
				x.X(`UPDATE ao.cards SET state_detail='', due_at=now() WHERE id=$1`, c.ID)
				return nil
			}
			if l.tookBack == nil { // the run ends as it would have: endRun only ends a live run, so it is set here; the exit, result and statistics stay
				x.X(`UPDATE ao.runs SET status='ok', fail_tag=NULL, reason='', work_back_at=now() WHERE id=$1 AND status='failed'`, r.ID)
			}
			o := classify(seen{run: &r, st: l.st, now: l.at, node: n.Cfg.Name, tookBack: l.tookBack, slug: c.Slug})
			return e.follow(x, c, g, n, &r, o, nil)
		},
	}
	return true
}
