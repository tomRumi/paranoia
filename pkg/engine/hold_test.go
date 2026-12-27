package engine_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

const passed = `{"verdict":"pass","summary":"done"}`

// onLimit is the report a harness leaves for a run that ended on the session limit, with the reset the CLI named (zero: none).
func onLimit(reset time.Time) string {
	at := int64(0)
	if !reset.IsZero() {
		at = reset.Unix()
	}
	return fmt.Sprintf(`{"stop_reason":"end_turn","summary":"You've hit your session limit","limit":{"kind":"session limit","resets_at":%d,"text":"You've hit your session limit"}}`, at)
}

// PAR-187 A2 and A3: the card waits until the named time and says so, starts by itself with no try used, and no other card of the provider starts a run before.
func TestALimitWithATimeHoldsTheProviderUntilThen(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.exec(`UPDATE ao.projects SET wip_limit=10, max_agents=10`)
	reset := time.Now().Add(9 * time.Second).Truncate(time.Second)
	var starts atomic.Int32
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		if starts.Add(1) == 1 {
			return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 12, Report: onLimit(reset)}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: passed}
	}
	first := r.card("demo", "meets the limit")
	r.move(first, "build")
	v := r.waitState(first, "waiting_provider", 10*time.Second)
	if !strings.Contains(v.Detail, "placeholder: the session limit is reached, goes on at") {
		t.Fatalf("%+v", v)
	}
	second := r.card("demo", "comes after")
	r.move(second, "build")
	if v := r.waitState(second, "waiting_provider", 5*time.Second); !strings.Contains(v.Detail, "goes on at") {
		t.Fatalf("%+v", v)
	}
	r.waitState(first, "waiting_gate", 30*time.Second)
	r.waitState(second, "waiting_gate", 30*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id IN ($1,$2) AND started_at<$3 AND exit_code IS DISTINCT FROM 12`, first, second, reset); n != 0 {
		t.Fatalf("%d runs started before the reset", n)
	}
	if r.runs(first) != 2 || r.runs(second) != 1 || r.count(`SELECT count(*) FROM ao.history WHERE action='run.retry'`) != 0 {
		t.Fatalf("runs %d and %d, or a try was used", r.runs(first), r.runs(second))
	}
}

// A held card takes no place in the queue for a slot (condition 4 of the review).
func TestAHeldCardWaitsForTheProviderNotForASlot(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.exec(`UPDATE ao.providers SET hold_since=now(), hold_until=now()+interval '1 hour', hold_kind='weekly limit', hold_timed=true`)
	r.exec(`INSERT INTO ao.settings(key,value) VALUES ('max_agents_global','0') ON CONFLICT (key) DO UPDATE SET value='0'`)
	id := r.card("demo", "held")
	r.move(id, "build")
	if v := r.waitState(id, "waiting_provider", 5*time.Second); !strings.Contains(v.Detail, "the weekly limit is reached, goes on at") || r.runs(id) != 0 {
		t.Fatalf("%+v", v)
	}
}

// Condition 8: a hold without a time is tried by one card first; when that run ends well the others go on.
func TestAHoldWithoutATimeIsTriedByOneCardFirst(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.exec(`UPDATE ao.projects SET wip_limit=10, max_agents=10`)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 3 * time.Second, Result: passed}
	}
	r.exec(`UPDATE ao.providers SET hold_since=now()-interval '5 minutes', hold_until=now()-interval '1 second', hold_seen=now(), hold_kind='usage limit', hold_timed=false`)
	a, b := r.card("demo", "a"), r.card("demo", "b")
	r.move(a, "build")
	r.running(a)
	r.move(b, "build")
	if v := r.waitState(b, "waiting_provider", 2*time.Second); !strings.Contains(v.Detail, "tries again at") || r.runs(b) != 0 {
		t.Fatalf("%+v", v)
	}
	r.waitState(a, "waiting_gate", 15*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.providers WHERE hold_since IS NOT NULL`); n != 0 {
		t.Fatalf("the hold is still on: %d", n)
	}
	r.waitState(b, "waiting_gate", 45*time.Second)
}

// PAR-187 A4 and A5: what was handed in before the model's last word counts; a fault of the harness stays one.
func TestAHandedInResultStandsWhenTheModelFailsAfterIt(t *testing.T) {
	dbtest.Parallel(t)
	for _, c := range []struct {
		name, state string
		b           fakes.Behaviour
		held        int
	}{
		{"the limit", "waiting_gate", fakes.Behaviour{Exit: 12, Result: passed, Report: onLimit(time.Now().Add(time.Hour))}, 1},
		{"an overload holds nobody", "waiting_gate", fakes.Behaviour{Exit: 12, Result: passed}, 0},
		{"a full context", "waiting_gate", fakes.Behaviour{Exit: 15, Result: passed}, 0},
		{"a server error of the model", "waiting_gate", fakes.Behaviour{Exit: 13, Result: passed, Report: `{"stop_reason":"model_error"}`}, 0},
		{"a fault of the harness", "blocked", fakes.Behaviour{Exit: 13, Result: passed, Report: `{"stop_reason":"end_turn"}`}, 0},
		{"a limit nobody named, outside exit 12", "blocked", fakes.Behaviour{Exit: 13, Report: onLimit(time.Now().Add(time.Hour))}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, engine.Config{})
			c.b.After = 50 * time.Millisecond
			r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return c.b }
			id := r.card("demo", "after the result")
			r.move(id, "build")
			r.waitState(id, c.state, 20*time.Second)
			if n := r.count(`SELECT count(*) FROM ao.providers WHERE hold_since IS NOT NULL`); n != c.held {
				t.Fatalf("%d holds, want %d", n, c.held)
			}
		})
	}
}
