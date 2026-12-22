package gate

import (
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/engine/fakes"
)

// M6.2: "one publish, never two" and "one restore point per key" under the faults that matter (design 4.6, "The window, plainly"): the engine fails or dies BETWEEN the
// outside call and the commit that records it (hook `after_call`), the answer of the call is lost after the work was done, or the engine process is replaced. The rule
// lives in the engine's publish step (connectorTick: the effect row is committed first; effect_check before any publish), and EG's invariants and the fake connector's
// per-key counters carry it: nothing here asks the connector's own memory to be clever.

// publishKey is the effect key of the card's publish.
func publishKey(w *World, card int64) string {
	w.T.Helper()
	return w.Str(`SELECT key FROM ao.effects WHERE kind='publish' AND card_id=$1`, card)
}

func attemptsFailed(w *World, card int64) int {
	return w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed'`, card)
}

// atTheGate walks a card to the publish gate (n15), the restore points taken.
func atTheGate(t *testing.T, w *World, title string) int64 {
	id := w.NewCard(title)
	w.WalkTo(id, "n15", "waiting_gate")
	return id
}

func requireOnePublish(t *testing.T, w *World, id int64) {
	t.Helper()
	key := publishKey(w, id)
	if n := w.CN.Published(key); n != 1 {
		t.Fatalf("publish was called %d times for %s, want exactly 1", n, key)
	}
	if d := w.CN.DoublePublished(); len(d) != 0 {
		t.Fatalf("published twice: %v", d)
	}
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND status='done' AND card_id=$1`, id); n != 1 {
		t.Fatalf("publish effects done: %d, want 1", n)
	}
	w.RequireHealthy("after the publish window")
}

// The engine dies after publish was done and before `done` was recorded: the row says started; the next tick asks effect_check (applied) and publishes nothing.
func TestACrashBetweenThePublishAndItsRecordPublishesOnce(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "crash after publish")
	w.FailNext(id, "after_call", 1)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain() // the failed attempt waits out its pause: the window is open
	key := publishKey(w, id)
	if got := w.Str(`SELECT status FROM ao.effects WHERE key=$1`, key); got != "started" {
		t.Fatalf("in the window the effect row says %q, want started", got)
	}
	if n := w.CN.Published(key); n != 1 {
		t.Fatalf("the publish call was made %d times before the crash, want 1 (the fault did not fire in the window)", n)
	}
	if attemptsFailed(w, id) != 1 {
		t.Fatalf("the injected failure was not counted")
	}
	w.Restart() // and the process is replaced: nothing is carried over in memory
	w.WalkTo(id, "", "done")
	requireOnePublish(t, w, id)
}

// The call is made and its answer never arrives (a timeout after the work was done): the retry finds it applied.
func TestAPublishWhoseAnswerWasLostIsNotPublishedAgain(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "lost answer")
	lost := 0
	w.CN.AnswerLost = func(verb, key string) bool {
		if verb == "publish" && lost < 2 { // two lost answers, the third attempt would block the card: one is enough to prove it; two prove the retry is repeatable
			lost++
			return true
		}
		return false
	}
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if lost != 1 {
		t.Fatalf("lost answers: %d (the first retry found the publish applied, so exactly one answer is lost)", lost)
	}
	requireOnePublish(t, w, id)
}

// The engine dies before the first tick of the connector step is committed: no effect row exists, so nothing was called; the step starts again and publishes once.
func TestACrashBeforeThePublishRowIsCommittedPublishesOnce(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "crash before the row")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.FailNext(id, "before_commit", 2)
	w.WalkTo(id, "", "done")
	if attemptsFailed(w, id) == 0 {
		t.Fatalf("the injected failure never fired")
	}
	requireOnePublish(t, w, id)
}

// After a crash in the window the connector can no longer say (unknown): the engine never publishes again by itself, the count stays 1, and a Re-run asks again.
func TestACrashInTheWindowThenUnknownNeverPublishesAgain(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "crash then unknown")
	w.FailNext(id, "after_call", 1)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	w.CN.Unknown = true
	w.WalkTo(id, "n20", "running") // the read-only Live check looks first (design 4.6)
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.Settle()
	key := publishKey(w, id)
	if v := w.View(id); v.State != "blocked" || v.Tag != "INFRA" || v.Node != "n16" {
		t.Fatalf("unknown after the window must block the card at the connector: %s", v)
	}
	if n := w.CN.Published(key); n != 1 {
		t.Fatalf("publish was called %d times with the state unknown, want the 1 from before the crash", n)
	}
	w.Advance(0)
	w.CN.Unknown = false
	if _, err := w.Cmd(w.AsOwner(), cmdRerun(id, "n16")); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	requireOnePublish(t, w, id)
}

// A restore point is taken once per key when the engine is cut off between the call and its record (the point's call, then its verify).
func TestARestorePointIsTakenOncePerKeyUnderTheWindow(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("restore window")
	w.FailNext(id, "after_call", 2) // the first restore-point ask is cut off after its call, and the next one too
	w.WalkTo(id, "", "done")
	if attemptsFailed(w, id) < 2 {
		t.Fatalf("the injected failures never fired (%d)", attemptsFailed(w, id))
	}
	rows, err := w.Pool.Query(w.Ctx, `SELECT key FROM ao.effects WHERE kind='restore_point' AND card_id=$1 AND status='done'`, id)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for rows.Next() {
		var k string
		rows.Scan(&k)
		keys = append(keys, k)
	}
	rows.Close()
	if len(keys) != 2 {
		t.Fatalf("restore points done: %v, want the one before Implement and the one at the publish gate", keys)
	}
	for _, k := range keys {
		if n := w.CN.Taken(k); n != 1 {
			t.Fatalf("restore point %s was really taken %d times, want 1", k, n)
		}
	}
	requireOnePublish(t, w, id)
}

// A restore point whose answer is lost stops the work that needed it (design 4.6: Blocked INFRA, no wake); a Re-run asks again under the same key and the point is
// not taken a second time.
func TestALostRestorePointAnswerBlocksThenIsNotTakenTwice(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("lost restore answer")
	lost := 0
	w.CN.AnswerLost = func(verb, key string) bool {
		if verb == "restore_point" && lost < 1 {
			lost++
			return true
		}
		return false
	}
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
		t.Fatalf("a lost restore point must block the card at Implement: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n8'`, id); n != 0 {
		t.Fatalf("Implement was woken %d times without its restore point", n)
	}
	if _, err := w.Cmd(w.AsOwner(), cmdRerun(id, "n8")); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if lost != 1 {
		t.Fatalf("lost answers: %d", lost)
	}
	for _, k := range []string{w.Str(`SELECT key FROM ao.effects WHERE kind='restore_point' AND card_id=$1 ORDER BY started_at LIMIT 1`, id)} {
		if n := w.CN.Taken(k); n != 1 {
			t.Fatalf("restore point %s was taken %d times, want 1", k, n)
		}
	}
	requireOnePublish(t, w, id)
}

// Keys come from cards.uid, never from a database id (design 4.6, D19): after a point-in-time recovery an id can be reused by a new card, and the old card's publish
// key would then answer `applied` for it. Two cards publish once each, under keys that carry their own uid and no id.
func TestOutsideKeysCarryTheCardUIDNotItsID(t *testing.T) {
	w := NewWorld(t, Options{})
	a, b := w.NewCard("first"), w.NewCard("second")
	for _, id := range []int64{a, b} {
		w.WalkTo(id, "", "done")
	}
	for _, id := range []int64{a, b} {
		uid := w.Str(`SELECT uid::text FROM ao.cards WHERE id=$1`, id)
		rows, err := w.Pool.Query(w.Ctx, `SELECT key FROM ao.effects WHERE card_id=$1 AND kind IN ('publish','restore_point')`, id)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			var k string
			rows.Scan(&k)
			n++
			if !strings.Contains(k, uid) {
				t.Fatalf("effect key %q does not carry the card's uid %s", k, uid)
			}
			if strings.Contains(k, fmt.Sprintf("card:%d:", id)) {
				t.Fatalf("effect key %q carries the database id", k)
			}
		}
		rows.Close()
		if n != 3 {
			t.Fatalf("card %d has %d effects, want 3 (two restore points and the publish)", id, n)
		}
		requireOnePublish(t, w, id)
	}
	if publishKey(w, a) == publishKey(w, b) {
		t.Fatal("two cards share one publish key")
	}
}
