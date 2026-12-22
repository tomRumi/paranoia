package gate

import (
	"context"
	"strings"
	"testing"
)

// Review R2 (slice 6): a publish that ran and broke the target was told to the owner as "Nothing is published. Fix it, then Re-run" (the guard's ok:false read as a refusal), and the
// restore Decision came only after a Re-run. This goes through the REAL guard (pkg/connector, the seed's fake connector in broken_after_publish mode): the unguarded engine fake cannot
// show what the guard does to a publish's answer.
func brokenPublishWorld(t *testing.T, title string) (*World, int64) {
	w := NewWorld(t, Options{Guard: map[string]any{"health": "broken_after_publish"}})
	id := atTheGate(t, w, title)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	return w, id
}

func TestAPublishThatRanAndBrokeTheTargetAsksRestoreOrKeepAtOnce(t *testing.T) {
	w, id := brokenPublishWorld(t, "publish breaks the target")
	v := w.View(id)
	if strings.Contains(v.Detail, "Nothing is published") {
		t.Fatalf("the publish ran; the card must not say nothing is published: %s", v)
	}
	if v.State != "blocked" || v.Tag != "OWNER" {
		t.Fatalf("the owner must be asked at once: %s", v)
	}
	if !strings.Contains(v.Detail, "does not work") || !strings.Contains(v.Detail, "publish ran") {
		t.Fatalf("the words must say the publish ran and the target does not work: %q", v.Detail)
	}
	item, opts := openDecision(w, id)
	if item == 0 || opts != `["restore", "keep"]` {
		t.Fatalf("the owner's question must be restore or keep: item=%d options=%s", item, opts)
	}
	if st := w.Str(`SELECT status FROM ao.effects WHERE kind='publish' AND card_id=$1`, id); st != "done" {
		t.Fatalf("the publish happened; the effect must say so (done), not %q", st)
	}
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n20'`, id); n != 0 {
		t.Fatalf("no Live check is started on a target the guard found broken: %d runs", n)
	}
	// Re-asking never publishes again by itself.
	w.Settle()
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND card_id=$1`, id); n != 1 {
		t.Fatalf("publish effects: %d, want 1", n)
	}
}

func TestAKeptBrokenPublishGoesOnToTheLiveCheck(t *testing.T) {
	w, id := brokenPublishWorld(t, "publish breaks the target, kept")
	item, _ := openDecision(w, id)
	if err := decide(w, w.AsOwner(), id, item, "keep"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(id); v.Node != "n20" {
		t.Fatalf("keep follows the publish's next edge to the Live check: %s", v)
	}
}

// Restore through the REAL guard (R2's missing half): the owner chose restore on the publish that broke the target, the connector's restore ran under the guard's health look, and the
// target is healthy again. This needs a connector that behaves like a target: the seed fake's restore undoes what its publish did.
func TestRestoreAfterABrokenPublishPutsTheTargetBackThroughTheRealGuard(t *testing.T) {
	w, id := brokenPublishWorld(t, "publish breaks the target, restored")
	g := w.Conn.(*realGuard)
	ask := func(verb string, in any) string {
		b, err := g.Call(context.Background(), Project, verb, in)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return string(b)
	}
	if h := ask("health", nil); !strings.Contains(h, `"ok": false`) && !strings.Contains(h, `"ok":false`) {
		t.Fatalf("before the restore the target must be broken (the test's premise): %s", h)
	}
	item, _ := openDecision(w, id)
	if err := decide(w, w.AsOwner(), id, item, "restore"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	v := w.View(id)
	if v.State != "blocked" || v.Tag != "OWNER" || !strings.Contains(v.Detail, "Restored to restore point") {
		t.Fatalf("the restore must have run and the owner be told where the card stays: %s", v)
	}
	if h := ask("health", nil); !strings.Contains(h, `"ok": true`) && !strings.Contains(h, `"ok":true`) {
		t.Fatalf("after the restore the target must work again: %s", h)
	}
	if e := ask("effect_check", map[string]any{"key": w.Str(`SELECT key FROM ao.effects WHERE kind='publish' AND card_id=$1`, id)}); !strings.Contains(e, "not_applied") {
		t.Fatalf("the restore took the publish away, effect_check must say so: %s", e)
	}
}
