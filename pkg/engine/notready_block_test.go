package engine_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/ready"
)

// Journey 4, step 4.3 (red list 2026-11-20): four runs failed in three minutes with INFRA and the card sat in Refinement for good: an environment problem that does not go away
// only ever made the card wait, and nothing reached the Inbox. The existing path is kept (an environment problem waits, asked again by itself, with a growing pause) and its end is
// added to it: when the same step could not start NotReadyBlockAfter times in a row, the card is Blocked INFRA through the same block every configuration problem uses, in
// words that say how often and what the problem is, with its failure item in the Inbox. Re-run starts the count again.
func TestAnEnvironmentProblemThatRepeatsBlocksTheCardAndReachesTheInbox(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "git_helper", "The git helper could not bring the card's branch to this agent's copy. The run is asked again by itself.", "", 0)}
	r := newRig(t, engine.Config{ReadyRetry: 50 * time.Millisecond, NotReadyBlockSpan: time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	id := r.card("demo", "stuck")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 20*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "4 times in a row") || !strings.Contains(v.Detail, "git helper could not bring") || !strings.Contains(v.Detail, "Re-run") {
		t.Fatalf("the card is blocked, but not in words that say how often, what and what to do: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND fail_tag='INFRA' AND started_at IS NULL`, id); n != engine.NotReadyBlockAfter {
		t.Fatalf("not ready runs before the block: %d, want %d", n, engine.NotReadyBlockAfter)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='failure' AND status='open'`, id); n != 1 {
		t.Fatalf("the Inbox holds %d failure items for the card, want 1", n)
	}
	if h := r.slotsHeld(id); h != 0 || len(r.fl.Names()) != 0 {
		t.Fatalf("a slot (%d) or a container (%v) is held by a blocked card that never started", h, r.fl.Names())
	}
	// the owner fixes the cause and presses Re-run: the count starts again, and the card goes on
	sr.set(okReport(), nil)
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 15*time.Second)
}

// After a Re-run that is still not ready, the card waits again and is blocked again only after the full count, not at once.
func TestTheCountOfNotReadyRunsStartsAgainAfterAReRun(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "squid_down", "The egress proxy is down (no route). The run is asked again by itself.", "", 0)}
	r := newRig(t, engine.Config{ReadyRetry: 600 * time.Millisecond, NotReadyBlockSpan: time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	id := r.card("demo", "again")
	r.move(id, "build")
	r.waitState(id, "blocked", 30*time.Second)
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_infra", 10*time.Second)
	r.staysWaiting(id, 1500*time.Millisecond) // one run, then the first pause: not the fifth failure of a row that began before the Re-run
}
