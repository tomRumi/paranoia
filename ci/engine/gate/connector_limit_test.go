package gate

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// Defect found by reading (M6.3 step 4): a real connector call takes 20-60 s (a snapshot about 30 s, a restore 19-41 s) and the engine gave an outside call one TxTimeout (15 s), the admin
// client 90 s and the broker its own 300 s: three numbers, so every real restore point, restore and publish was cut. The one number is the project's `timeout_seconds` in its connector_config
// (pkg/connlimit); the broker cuts the connector at it, the admin client waits as the context allows, and the engine bounds a connector ask by n calls of it plus one TxTimeout.
// The scale here: TxTimeout one second, a "slow" call 2.5 s (longer than TxTimeout, shorter than the limit), the limit 6 s.

const slowLimit = 6 * time.Second

// slowWorld is a world whose TxTimeout is one second and whose project's connector may take slowLimit.
func slowWorld(t *testing.T) *World { return slowWorldAt(t, time.Second, slowLimit) }

// slowWorldAt is the same with its own scale. A transaction bound of one second is below what an ordinary transition costs on a box that runs other work (a loaded database answers in
// seconds): a test that counts failed attempts needs a bound its own transitions stay under on that box, with the slow call still longer than it.
func slowWorldAt(t *testing.T, tx, limit time.Duration) *World {
	t.Helper()
	w := NewWorld(t, Options{})
	w.Cfg.TxTimeout = tx
	w.X(`UPDATE ao.projects SET connector_config=jsonb_build_object('timeout_seconds', $2::int) WHERE slug=$1`, Project, int(limit/time.Second))
	w.Restart()
	return w
}

// A restore point and a publish that take longer than one TxTimeout, inside the limit, succeed through the engine: no failed attempt, one point, one publish. While the call runs the
// card's row is not locked (the engine holds no transaction across the call) and its lease already covers the whole ask (else a second claim would take the card and ask again).
func TestAConnectorCallLongerThanTheTransactionBoundSucceeds(t *testing.T) {
	w := slowWorldAt(t, 3*time.Second, 12*time.Second) // a call of 4 s: longer than the 3 s bound, a third of the 12 s limit
	var lease int
	var lockErr error
	w.CN.Delay = func(verb string) time.Duration {
		switch verb {
		case "restore_point", "publish":
			if verb == "restore_point" && lease == 0 {
				id := int64(w.Int(`SELECT id FROM ao.cards WHERE state<>'idle' ORDER BY id DESC LIMIT 1`))
				lease = w.Int(`SELECT coalesce(extract(epoch from claimed_until-now()),0)::int FROM ao.cards WHERE id=$1`, id)
				tx, err := w.Pool.Begin(w.Ctx)
				if err == nil {
					_, lockErr = tx.Exec(w.Ctx, `SELECT 1 FROM ao.cards WHERE id=$1 FOR UPDATE NOWAIT`, id)
					tx.Rollback(w.Ctx)
				}
			}
			return 4 * time.Second
		}
		return 0
	}
	id := atTheGate(t, w, "slow connector")
	if lockErr != nil {
		t.Fatalf("the card row was locked while the connector call ran: %v", lockErr)
	}
	if lease < 30 { // 3 calls x 12 s + 3 s answer + pause
		t.Fatalf("while the restore point is being taken the lease has %d s left; it must cover the whole ask (about 40 s)", lease)
	}
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if n := attemptsFailed(w, id); n != 0 {
		t.Fatalf("%d attempts failed for calls that took 4 s of a 12 s limit: %q", n, w.Strs(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed'`, id))
	}
	for _, k := range w.Strs(`SELECT key FROM ao.effects WHERE kind='restore_point' AND card_id=$1`, id) {
		if n := w.CN.Taken(k); n != 1 {
			t.Fatalf("restore point %s taken %d times, want 1", k, n)
		}
	}
	requireOnePublish(t, w, id)
}

// A restore point that runs over the project's limit is cut by the broker (here: the fake plays it) and the card is Blocked INFRA in words, with no wake: the work that needed the point
// is not started (design 4.6).
func TestARestorePointOverTheLimitBlocksTheCardInWords(t *testing.T) {
	w := slowWorld(t)
	w.CN.Limit = 2 * time.Second
	w.CN.Delay = func(verb string) time.Duration {
		if verb == "restore_point" {
			return 5 * time.Second
		}
		return 0
	}
	id := w.NewCard("restore point over the limit")
	w.Settle()
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40 && w.View(id).State != "blocked"; i++ {
		w.Settle()
		if v := w.View(id); v.State == "running" {
			w.FinishGolden(id)
		} else if v.State == "waiting_gate" {
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		}
	}
	v := w.View(id)
	if v.State != "blocked" || v.Tag != "INFRA" || v.Node != "n8" {
		t.Fatalf("a restore point over the limit must block the card at Implement: %s", v)
	}
	why := w.Str(`SELECT state_detail FROM ao.cards WHERE id=$1`, id)
	if !strings.Contains(why, "restore point") || !strings.Contains(why, "timed out") {
		t.Fatalf("the words do not say the restore point timed out: %q", why)
	}
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n8'`, id); n != 0 {
		t.Fatalf("Implement was woken %d times without its restore point", n)
	}
}

// A publish that runs over the limit has an unknown outcome (it may have been done): the engine never publishes again by itself; the connector says unknown, the Live check looks, and the
// owner is asked (a Decision), the publish count stays 1.
func TestAPublishOverTheLimitIsAnUnknownOutcomeForTheOwner(t *testing.T) {
	// This test counts failed attempts, so it needs the transaction bound its own transitions stay under on a loaded box (slowWorldAt): at 1 s a transition that took longer than the bound was a
	// failed attempt of its own and the count was wrong (14 copies of the test at once on 6 cores: 1 run in 42 failed). The cut is the connector's own 2 s limit, set below, under that bound.
	w := slowWorldAt(t, 3*time.Second, 12*time.Second)
	id := atTheGate(t, w, "publish over the limit")
	w.CN.Limit = 2 * time.Second
	w.CN.Delay = func(verb string) time.Duration {
		if verb == "publish" {
			return 5 * time.Second
		}
		return 0
	}
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain() // the first attempt is cut and fails; its pause is pending
	if attemptsFailed(w, id) != 1 {
		t.Fatalf("the cut publish was not counted as a failed attempt")
	}
	key := publishKey(w, id)
	if n := w.CN.Published(key); n != 1 {
		t.Fatalf("publish was done %d times in the cut call, want 1", n)
	}
	w.CN.Delay = nil
	w.CN.Unknown = true // the connector cannot say whether it happened
	w.WalkTo(id, "n20", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.Settle()
	if v := w.View(id); v.State != "blocked" || v.Tag != "INFRA" || v.Node != "n16" {
		t.Fatalf("an unknown outcome after the cut must wait for the owner at the connector: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting'`, id); n != 1 {
		t.Fatalf("Decisions waiting for the owner: %d, want 1", n)
	}
	if n := w.CN.Published(key); n != 1 {
		t.Fatalf("publish was called %d times, the engine must not publish again by itself (want 1)", n)
	}
	w.RequireHealthy("after a publish over the limit")
}

// The engine's own bound derives from the same number: a connector that never answers (nor honours its limit) is given up on after calls x limit + TxTimeout, not never and not at TxTimeout.
func TestAConnectorThatNeverAnswersIsCutAtTheDerivedBound(t *testing.T) {
	w := slowWorld(t)
	w.X(`UPDATE ao.projects SET connector_config='{"timeout_seconds":1}' WHERE slug=$1`, Project) // bound of the 3-call restore ask: 3 x 1 s + 1 s
	w.CN.Delay = func(verb string) time.Duration {
		if verb == "restore_point" {
			return time.Hour
		}
		return 0
	}
	id := w.NewCard("never answers")
	w.Settle()
	t0 := time.Now()
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40 && w.View(id).State != "blocked"; i++ {
		w.Settle()
		if v := w.View(id); v.State == "running" {
			w.FinishGolden(id)
		} else if v.State == "waiting_gate" {
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if v := w.View(id); v.State != "blocked" || v.Tag != "INFRA" || v.Node != "n8" {
		t.Fatalf("a connector that never answers must block the card at Implement: %s", v)
	}
	if d := time.Since(t0); d < 4*time.Second || d > 40*time.Second {
		t.Fatalf("given up after %v, want about 4 s (3 x 1 s + 1 s); over 40 s a busy server can be the cause", d)
	}
}

// A publish that outlasts the claim's first hold, with a second engine asking for work all the time it runs, is asked once (PAR-22).
func TestASecondEngineDoesNotAskForARunningPublish(t *testing.T) {
	w := slowWorldAt(t, 3*time.Second, 12*time.Second)
	asked := 0
	w.CN.Delay = func(verb string) time.Duration {
		if verb != "publish" {
			return 0
		}
		if asked++; asked == 1 {
			for stop := time.Now().Add(9 * time.Second); time.Now().Before(stop); time.Sleep(200 * time.Millisecond) { // past 3 s and the pause
				if _, err := engine.Tick(w.Ctx, w.Eng); err != nil {
					t.Error(err)
				}
			}
		}
		return 0
	}
	id := atTheGate(t, w, "slow publish")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if asked != 1 || attemptsFailed(w, id) != 0 {
		t.Fatalf("publish asked %d times, %d failed attempts", asked, attemptsFailed(w, id))
	}
	requireOnePublish(t, w, id)
}
