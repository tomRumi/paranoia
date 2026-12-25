package engine

import (
	"encoding/json"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/hold"
)

// A provider whose subscription limit is reached is held (pkg/hold): the run that met it ends as a wait, and no card starts a run of that provider until the hold ends.

// holdLook is how soon a held card looks again: at once when the hold ends, and within half a minute, because a hold can be lifted and an episode without a time lasts only while cards ask.
func holdLook(s hold.State, now time.Time) time.Duration {
	return max(time.Second, min(30*time.Second, s.Until.Sub(now)+time.Second))
}

// heldBack makes the card wait when the agent's provider is held. It is asked before the slots are counted: a held card takes no place in the queue for one.
func (e *eng) heldBack(tx Tx, c *card, agent string) bool {
	provider, s, err := hold.OfAgent(tx.ctx, tx, agent)
	if err != nil {
		panic(err)
	}
	now := time.Now()
	if !s.Holds(now) {
		return false
	}
	if err := hold.Seen(tx.ctx, tx, provider, now); err != nil {
		panic(err)
	}
	e.wait(tx, c, "waiting_provider", s.Words(now), holdLook(s, now))
	return true
}

// holdAfter keeps the provider's hold up to date with a run's ending: a run that ended on the limit sets it, also when its handed-in result stands; a run that ended well ends a hold
// without a time. It returns the hold this run set, nil when it set none.
func (e *eng) holdAfter(tx Tx, r *liveRun, st contract.ContainerState, o outcome, asked error) *hold.State {
	if asked != nil || o.end == nil || !st.Exists || st.Status != "exited" {
		return nil
	}
	l := limitMet(st.ExitCode, st.Report)
	if l == nil {
		if o.end.status == "ok" || o.end.status == "parked" {
			if err := hold.Passed(tx.ctx, tx, r.ID); err != nil {
				panic(err)
			}
		}
		return nil
	}
	var provider int64
	tx.Q1(`SELECT provider_id FROM ao.runs WHERE id=$1`, []any{r.ID}, &provider)
	s, err := hold.Set(tx.ctx, tx, provider, *l, hold.Backoff(tx.ctx, tx), time.Now())
	if err != nil {
		panic(err)
	}
	return &s
}

// resultStands says whether an exit is the model's last word rather than the run's: its limit (12), a refused sign-in (11), a full context (15) or a server error of its API. A result the
// agent handed in, or a question it asked, before that counts. Every other exit 13 is the harness's own fault and stays one.
func resultStands(code int, report json.RawMessage) bool {
	switch code {
	case 11, 12, 15:
		return true
	case 13:
		var r struct {
			Stop string `json:"stop_reason"`
		}
		return json.Unmarshal(report, &r) == nil && r.Stop == "model_error"
	}
	return false
}

// handedIn says whether the agent submitted a typed result.
func handedIn(result json.RawMessage) bool {
	var res reported
	return json.Unmarshal(result, &res) == nil && res.Verdict != ""
}
