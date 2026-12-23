package gate

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// Findings of the independent check of the second fix round (evidence/slice1b-check/report.md). Each test was red on the engine as it was.

// Finding 2: /healthz was blind. The overdue/blocked query was a SQL syntax error whose error was thrown away, so blocked, active and overdue were always 0.
func TestHealthReportsWhatTheDatabaseHolds(t *testing.T) {
	w := NewWorld(t, Options{})
	a := w.NewCard("running")
	w.WalkTo(a, "n3", "running")
	b := w.NewCard("blocked")
	w.WalkTo(b, "n3", "running")
	w.Finish(b, fakes.Exit{Code: 15})
	w.Settle()
	w.X(`UPDATE ao.cards SET due_at = now() - interval '42 seconds' WHERE id=$1`, a)
	h := w.Eng.Health(w.Ctx)
	if h.LastError != "" {
		t.Fatalf("health could not read the database: %s", h.LastError)
	}
	if h.Blocked != 1 || h.Active != 1 {
		t.Fatalf("health says %d blocked and %d active; the database has 1 and 1", h.Blocked, h.Active)
	}
	if h.MaxOverdueSecs < 41 || h.MaxOverdueSecs > 60 {
		t.Fatalf("health says the most overdue card is %.1f s overdue; it is 42 s", h.MaxOverdueSecs)
	}
}

// Finding 3 (F12 regression): after the owner answers "continue" to a rounds-exceeded question, a SECOND rounds-exceeded reused the old key and left the card Blocked with no
// open question at all.
func TestASecondRoundsExceededAsksAgain(t *testing.T) {
	w := NewWorld(t, Options{Rounds: 1})
	w.CheckEvery = true
	id := w.NewCard("rounds twice")
	w.WalkTo(id, "n4", "waiting_gate")
	sendBack := func() {
		v := w.View(id)
		if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "again"}); err != nil {
			t.Fatal(err)
		}
		w.Settle()
		if w.View(id).State == "running" {
			w.FinishGolden(id)
			w.Settle()
		}
	}
	question := func(when string) int64 {
		var item int64
		if w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, id) != 1 || w.View(id).State != "blocked" {
			t.Fatalf("%s: the card should be blocked with exactly one open question: %s", when, w.View(id))
		}
		item = int64(w.Int(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, id))
		return item
	}
	sendBack() // round 1 (cap 1)
	sendBack() // round 2 > cap
	item := question("first time")
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "decide", Card: id, Item: item, Option: "continue"}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if w.View(id).State == "running" {
		w.FinishGolden(id)
		w.Settle()
	}
	sendBack()
	if w.View(id).State == "waiting_gate" {
		sendBack()
	}
	question("second time")
}

// Finding 4: SIGTERM counted against the card. A step cut short because the ENGINE is stopping is not the card's failure: three clean restarts during a slow start Blocked a
// healthy card with "gave up".
func TestShutdownDuringAStartDoesNotCountAgainstTheCard(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("sigterm")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ { // four stops in a row, each while the container is being started
		ctx, cancel := context.WithCancel(w.Ctx)
		w.FL.StartHook = func(c context.Context, s contract.WakeSpec) error {
			cancel() // SIGTERM: the engine's context ends, and the start is cut short
			<-c.Done()
			return c.Err()
		}
		for j := 0; j < 3; j++ {
			engine.Tick(ctx, w.Eng)
		}
		cancel()
		w.FL.StartHook = nil
		w.Advance(30 * time.Second)
	}
	v := w.View(id)
	if v.State == "blocked" {
		t.Fatalf("four clean restarts blocked the card: %s", v)
	}
	w.Settle()
	if v := w.View(id); v.State != "running" {
		t.Fatalf("after the restarts the card should have started: %s", v)
	}
}

// The coordinator's decision on placement (design 4.9 move rows and the matrix of Appendix A): leaving a stage needs that stage's exit gates, Backlog has none, so Backlog to Build
// is allowed where the matrix has it. What stays true: there is no way to Done without the gates of the stage before Done.
func TestBacklogToBuildIsAllowedAndDoneStillNeedsTheQAGates(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("straight to build")
	if err := w.Move(id, "build"); err != nil {
		t.Fatalf("Backlog to Build is in the owner's row and Backlog has no exit gate: %v", err)
	}
	w.WalkTo(id, "n15", "waiting_gate")
	if w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n4'`, id) != 0 {
		t.Fatal("the refinement gate was never in this card's way")
	}
	if err := w.Move(id, "done"); err == nil {
		t.Fatal("a card at the publish gate was moved to Done by hand with the gate unpassed")
	}
	w.WalkTo(id, "", "done")
	if w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n15' AND chosen='approve' AND status='decided'`, id) != 1 {
		t.Fatal("the card is in Done and the publish gate was not approved")
	}
	w.RequireHealthy("a card that entered the flow in Build")
}

// A move to the column the card is already in is refused with those words (409, "is already in"), not with the moves table's general "the workflow does not allow it": the
// table has no cell on its diagonal, so both refuse and only the words tell the owner what happened. Found by EG5's sample (mutant move-to-same-column-allowed survived the suite).
func TestAMovedCardIsToldItIsAlreadyThere(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("already here")
	for _, to := range []string{"backlog", "build"} {
		if to != "backlog" {
			if err := w.Move(id, to); err != nil {
				t.Fatal(err)
			}
		}
		err := w.Move(id, to)
		if err == nil || !strings.Contains(err.Error(), "is already in") {
			t.Fatalf("moving a card to %s, where it is, answered %v; it should say it is already there", to, err)
		}
	}
}

// ---- tests added for the mutants the independent check found alive (slice1b-check, finding 5) ----

// A run that ends takes its container with it (design 4.5 G3: removal after the commit).
func TestAMovedCardLosesItsContainer(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("moved away")
	w.WalkTo(id, "n3", "running")
	name := w.RunOf(id)
	if !w.FL.Exists(name) {
		t.Fatal("no container to begin with")
	}
	if err := w.Move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if w.FL.Exists(name) {
		t.Fatalf("the card was moved to Backlog and its container %s is still there", name)
	}
}

// A container that was created and never started (a `podman run` cut short, or still starting) is STARTED by the next launch, never removed and made again: that is what
// started a run twice in the chaos soak when the box was slow. One container, one run, no attempt burned beyond the failed start.
func TestACreatedContainerIsStartedNotReplaced(t *testing.T) {
	w := NewWorld(t, Options{})
	first := true
	w.FL.Script = func(contract.WakeSpec) fakes.Behaviour {
		if first {
			first = false
			return fakes.Behaviour{CreatedOnly: true}
		}
		return fakes.Hold
	}
	id := w.NewCard("created only")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	name := w.RunOf(id)
	w.Advance(30 * time.Second)
	w.Settle()
	v := w.View(id)
	if v.State != "running" || !w.FL.Exists(name) {
		t.Fatalf("the created container should be started and the card run: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); n != 1 {
		t.Fatalf("one run expected, %d", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed'`, id); n > 1 {
		t.Fatalf("attempts burned: %d", n)
	}
}

// The lease of a claim outlasts the longest bounded step (TxTimeout, then the pause): a second claim cannot start a second launch of a start that is still within its bound.
func TestTheLeaseOutlastsTheStepItGuards(t *testing.T) {
	w := NewWorld(t, Options{})
	var lease float64
	w.OnClaimed = func(card int64) {
		w.Pool.QueryRow(w.Ctx, `SELECT extract(epoch FROM claimed_until - now()) FROM ao.cards WHERE id=$1`, card).Scan(&lease)
	}
	id := w.NewCard("lease")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	engine.Tick(w.Ctx, w.Eng)
	if bound := w.Cfg.TxTimeout.Seconds(); lease < bound {
		t.Fatalf("the lease is %.1f s and the step it guards may take %.0f s", lease, bound)
	}
}

// A bug found in QA sends the card back to Implement through the engine, not by a hand. The counted edge (applyEdge) voids the approvals of the gates from Implement on, whose work is done
// again: a reviewer who then moves Build to QA by hand may not use the old ones. The proposal's approval stands (PAR-81): the work is the same.
func TestABugLoopVoidsTheApprovalsOfTheStepsItRepeats(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("bug loop")
	w.WalkTo(id, "n13", "running")
	w.GiveEvidence(id, EvReport)
	w.Finish(id, fakes.Exit{Result: PassResult("bug")})
	w.Settle()
	if v := w.View(id); v.Stage != "build" || v.State != "running" {
		t.Fatalf("a bug in QA should send the card back into Build: %s", v)
	}
	reviewer := Who{"reviewer", false, w.Member}
	if _, err := w.Cmd(reviewer, contract.Command{Kind: "move", Card: id, ToStage: "qa"}); err == nil {
		t.Fatal("the reviewer moved Build to QA on approvals that were given before the card re-entered Build")
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id IN ('n11','n15') AND status='decided' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("%d approvals of the Build and Publish gates are still current after the card went back to Implement", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND status='decided' AND chosen='approve'`, id); n != 1 {
		t.Fatalf("%d current approvals of the proposal, want 1", n)
	}
}

// An approval closes its Inbox item itself, with the answer; the database trigger that withdraws a request when a card leaves its gate is the safety net, not the way (mutant
// approval-leaves-the-inbox-item-open survived).
func TestApprovalResolvesItsInboxItemWithTheAnswer(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("inbox")
	w.WalkTo(id, "n4", "waiting_gate")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if got := w.Str(`SELECT status||'/'||coalesce(answer,'') FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' ORDER BY id LIMIT 1`, id); got != "resolved/approve" {
		t.Fatalf("the approval request is %q, want resolved/approve", got)
	}
	if n := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='gate.withdrawn'`, id); n != 0 {
		t.Fatalf("the request was withdrawn by the safety net %d times instead of being answered", n)
	}
}

// A reviewer that answers with nonsense does not pass the gate (design 4.4: approve, send_back or escalate).
func TestAnAgentGateGivenNonsenseBlocksTheCard(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("nonsense")
	w.WalkTo(id, "n7", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("banana")})
	w.Settle()
	if v := w.View(id); v.State != "blocked" || v.Tag != "AGENT" || v.Node != "n7" {
		t.Fatalf("a verdict that is none of approve, send_back, escalate must block the card at the gate: %s", v)
	}
}

// When the connector cannot say whether a publish happened, the engine never publishes again by itself (design 4.6).
func TestAnUnknownPublishIsNeverPublishedAgain(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("unknown publish")
	w.WalkTo(id, "n15", "waiting_gate")
	w.CN.Unknown = true
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n20", "running") // the read-only Live check looks first (design 4.6)
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.Settle()
	v := w.View(id)
	if v.State != "blocked" || v.Node != "n16" || v.Tag != "INFRA" {
		t.Fatalf("an unknown publish state must block the card at the connector: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND status='unknown'`); n != 1 {
		t.Fatalf("the effect should be recorded as unknown (%d)", n)
	}
	uid := w.Str(`SELECT uid::text FROM ao.cards WHERE id=$1`, id)
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND status='done' AND card_id=$1`, id); n != 0 || len(w.CN.DoublePublished()) != 0 {
		t.Fatalf("a publish was made for %s with the state unknown", uid)
	}
}

// The build gate uses the verdict of the LATEST check run (design 4.4: "use that node's verdict in this round"): after a send-back the work is redone and checked again, and the
// new answer decides (mutant gate-uses-the-oldest-verdict survived the random walk, which rarely repeats the check).
func TestTheBuildGateUsesTheLatestCheckVerdict(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("latest verdict")
	w.WalkTo(id, "n10", "running")
	for _, it := range evidenceAfter["n10"] {
		w.GiveEvidence(id, it)
	}
	w.Finish(id, fakes.Exit{Result: PassResult("send_back")})
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("the first check said send_back: the card should be back in Implement: %s", v)
	}
	w.WalkTo(id, "n10", "running")
	w.FinishGolden(id) // this time the check approves
	w.Settle()
	if v := w.View(id); v.Node != "n13" || v.State != "running" {
		t.Fatalf("the second check approved: the gate must use it and the card must be in QA: %s", v)
	}
}

// Found by the chaos soak: a launch that was already under way when the run ENDED (the owner moved or blocked the card while Prepare and Inspect were slow on a loaded box) still
// started the container, and only the check after the start (step 3) put it out again: the agent ran for a few seconds for a run that no longer existed, and podman saw a second
// start of the same name. The launch looks at its run once more right before it starts anything.
func TestALaunchForARunThatEndedStartsNothing(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("ended while launching")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	moved := false
	w.FL.PrepareHook = func(ctx context.Context, s contract.WakeSpec) error {
		if !moved {
			moved = true
			if err := w.Move(id, "backlog"); err != nil { // the owner's move lands while the launch prepares
				t.Errorf("move: %v", err)
			}
		}
		return nil
	}
	w.Drain()
	if n := w.FL.TotalStarts(); n != 0 {
		t.Fatalf("a container was started for a run that had ended (%d starts)", n)
	}
	if !moved {
		t.Fatal("the launch never prepared: the test did not test anything")
	}
}

// One rule for every outside call (design 4.3): a transition commits what it knows, the call runs with no lock held, the answer is committed afterwards. Every call
// of a whole card's life (the manifest, prepare, inspect, start, the restore points, effect_check, publish) probes the card rows with FOR UPDATE NOWAIT: a card row
// held by the engine at that moment fails the probe.
func TestNoCardRowIsHeldDuringAnOutsideCall(t *testing.T) {
	w := NewWorld(t, Options{})
	seen := map[string]int{}
	var mu sync.Mutex
	probe := func(call string) {
		_, err := w.Pool.Exec(w.Ctx, `SELECT id FROM ao.cards FOR UPDATE NOWAIT`)
		mu.Lock()
		defer mu.Unlock()
		seen[call]++
		if err != nil {
			t.Errorf("a card row was held during %s: %v", call, err)
		}
	}
	w.CN.Err = func(verb, key string) error { probe("connector " + verb); return nil }
	w.FL.PrepareHook = func(ctx context.Context, s contract.WakeSpec) error { probe("prepare"); return nil }
	w.FL.StartHook = func(ctx context.Context, s contract.WakeSpec) error { probe("start"); return nil }
	w.FL.InspectHook = func(ctx context.Context, name string) error { probe("inspect"); return nil }
	id := w.NewCard("no lock")
	w.WalkTo(id, "", "done")
	for _, c := range []string{"connector manifest", "connector restore_point", "connector verify", "connector effect_check", "connector publish", "prepare", "start", "inspect"} {
		if seen[c] == 0 {
			t.Errorf("%s was never called: the probe saw %v", c, seen)
		}
	}
}

// A dependency that panics inside an outside call (the launcher, the readiness check) is one failed attempt of that card, not the end of the process (G2; fresh-eyes attack 4: the
// call and the cleanup that follows it were the one place nothing recovered).
func TestAPanicInAnOutsideCallIsOneFailedAttemptNotTheEndOfTheProcess(t *testing.T) {
	w := NewWorld(t, Options{})
	w.FL.StartHook = func(ctx context.Context, s contract.WakeSpec) error { panic("the launcher blew up") }
	id := w.NewCard("panic in a call")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	w.Settle() // a process that dies here takes the test with it
	v := w.View(id)
	if v.State != "blocked" || v.Tag != "INFRA" || !strings.Contains(v.Detail, "gave up after 3 attempts") {
		t.Fatalf("a launcher that panics three times must block the card with the reason, and the engine goes on: %s", v)
	}
}

// A run that was written for a readiness check this engine does not have (it restarted with the walls off) is ready by definition: it starts its work container. It used to call
// the check that is not there.
func TestARunWrittenForAReadinessCheckThatIsGoneStillStarts(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("ready check gone")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4 && w.RunOf(id) == ""; i++ {
		engine.Tick(w.Ctx, w.Eng)
	}
	w.X(`UPDATE ao.runs SET phase='ready' WHERE card_id=$1 AND status='starting'`, id)
	w.Settle()
	if v := w.View(id); v.State != "running" || w.RunOf(id) == "" || !w.FL.Exists(w.RunOf(id)) {
		t.Fatalf("the run must go on to its work container: %s", v)
	}
}

// The soak has no model to fall back on: only the invariants judge it. The break A10 "skipgate" makes the engine pass the Refinement owner gate by itself (it did not wait for the
// owner), and the invariants alone, with no golden-path expectation in the test, must say so. (Verification of the engine gate, finding 1: this break went unseen by all of them but
// the walk's model, because the decider was judged for the gates of the card's current stage only.) Without the switch the test is the ordinary healthy run.
func TestAnOwnerGateTheEngineSkippedIsSeenByTheInvariantsAlone(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true // every settle ends with all invariants; a violation fails the test here
	id := w.NewCard("skipped gate")
	for i := 0; i < 80 && w.View(id).State != "done"; i++ {
		w.Settle()
		switch v := w.View(id); v.State {
		case "idle":
			if err := w.Move(id, "refinement"); err != nil {
				t.Fatal(err)
			}
		case "running":
			w.FinishGolden(id)
		case "waiting_gate":
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		}
	}
	w.Settle()
	if v := w.View(id); v.State != "done" {
		t.Fatalf("the card did not reach Done: %s", v)
	}
	w.RequireHealthy("a card in Done")
}
