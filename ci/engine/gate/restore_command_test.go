package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// M6.2 part 3 (design 4.6, "The owner's Restore names both points and what each undoes"; section 13.4 "Restore: outward-facing, owner only"): the Restore button of the card page is the
// command `restore`, owner only, with a choice of point (start = the one taken before Implement's first write, gate = the one taken at the publish gate or refreshed before the publish).

func restoreCmd(w *World, who Who, card int64, point string) error {
	_, err := w.Cmd(who, contract.Command{Kind: "restore", Card: card, Option: point})
	return err
}

// pointOf is the connector id of the newest done point of one kind on the card: a gate point's key carries ":g<round>:v<visit>", the point before Implement's does not.
func pointOf(w *World, card int64, gate bool) string {
	op := "NOT LIKE"
	if gate {
		op = "LIKE"
	}
	return w.Str(`SELECT coalesce((SELECT output->>'id' FROM ao.effects WHERE kind='restore_point' AND status='done' AND card_id=$1 AND key `+op+` '%:g%:v%' ORDER BY ended_at DESC, started_at DESC LIMIT 1),'')`, card)
}

func TestARestoreIsTheOwnersAndRestoresTheChosenPoint(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "restore button")
	start, gate := pointOf(w, id, false), pointOf(w, id, true)
	if start == "" || gate == "" || start == gate {
		t.Fatalf("the card should hold two points (before Implement, at the gate): start=%q gate=%q", start, gate)
	}
	// a viewer (no move role) is stopped by the role guard before the owner rule; a login WITH a move role (the reviewer) reaches the owner rule, and only that rule refuses it
	for name, who := range map[string]Who{"a viewer": w.AsMember(), "a reviewer who is not the owner": reviewer(w)} {
		if err := restoreCmd(w, who, id, "gate"); err == nil {
			t.Fatalf("%s restored a card", name)
		} else if rf, ok := err.(contract.Refusal); !ok || rf.Code != 403 {
			t.Fatalf("%s: a restore must be refused with 403: %v", name, err)
		}
	}
	w.Settle()
	if n := w.CN.Calls("restore"); n != 0 {
		t.Fatalf("restore was called %d times for a member", n)
	}
	if err := restoreCmd(w, w.AsOwner(), id, "start"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if w.CN.Calls("restore") != 1 || w.CN.Restored(start) != 1 || w.CN.Restored(gate) != 0 {
		t.Fatalf("the owner chose the point before Implement: restore calls %d, start restored %d, gate restored %d", w.CN.Calls("restore"), w.CN.Restored(start), w.CN.Restored(gate))
	}
	if v := w.View(id); v.State != "blocked" || !strings.Contains(v.Detail, start) {
		t.Fatalf("after a restore the card is Blocked and names the point: %s", v)
	}
	if w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='restore.done'`, id) != 1 {
		t.Fatal("the restore left no history row")
	}
	if w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='restore.asked' AND actor_id=$2`, id, w.AsOwner().Actor) != 1 {
		t.Fatal("the owner's click left no history row naming the owner")
	}
	// a second click of the other point restores that one, once
	if err := restoreCmd(w, w.AsOwner(), id, "gate"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if w.CN.Calls("restore") != 2 || w.CN.Restored(gate) != 1 {
		t.Fatalf("second restore: calls %d, gate restored %d", w.CN.Calls("restore"), w.CN.Restored(gate))
	}
	w.RequireHealthy("after the owner's restores")
}

func TestARestoreAfterThePublishUndoesTheDoneCard(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "restore a done card")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n20", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.WalkTo(id, "", "done")
	requireOnePublish(t, w, id)
	if err := restoreCmd(w, w.AsOwner(), id, "gate"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if n := w.CN.Calls("restore"); n != 1 {
		t.Fatalf("restore was called %d times, want 1", n)
	}
	if n := w.CN.Calls("publish"); n != 1 {
		t.Fatalf("a restore must never publish: publish calls %d", n)
	}
}

func TestARestoreNeedsAPointOfThatKindAndAnIdleCard(t *testing.T) {
	w := NewWorld(t, Options{})
	fresh := w.NewCard("restore with no point")
	if err := restoreCmd(w, w.AsOwner(), fresh, "start"); err == nil {
		t.Fatal("a card with no restore point was restored")
	}
	id := atTheGate(t, w, "restore, bad point")
	if err := restoreCmd(w, w.AsOwner(), id, ""); err == nil {
		t.Fatal("a restore that names no point was accepted")
	}
	if err := restoreCmd(w, w.AsOwner(), id, "nonsense"); err == nil {
		t.Fatal("a restore of an unknown point was accepted")
	}
	w.Settle()
	if n := w.CN.Calls("restore"); n != 0 {
		t.Fatalf("restore was called %d times for refused commands", n)
	}
	w.RequireHealthy("after refused restores")
}

// fn-restore: the card's words must say what the connector said. A restore the connector refused restored nothing; a restore that ran on the target and did not end clean (its own
// check after it differs, or it stopped part way) restored something, and the card says that and what differs. Either way the card is Blocked as before (INFRA, the request kept for Re-run): only the words and the record differ, never the rule.
func TestARestoreThatRanButDiffersIsNotCalledNothingRestored(t *testing.T) {
	dbtest.Parallel(t)
	for _, tc := range []struct {
		name       string
		set        func(*World)
		want, deny []string
		ran        bool
	}{
		{"refused", func(w *World) { w.CN.RestoreRefuse = true }, []string{"refused to restore", "Nothing was restored"}, []string{"ran on the target"}, false},
		{"ran, check differs", func(w *World) { w.CN.RestoreDiffers = "FAIL public / sha256 18a8 vs snapshot 2e5e" }, []string{"ran on the target", "FAIL public / sha256 18a8 vs snapshot 2e5e"}, []string{"Nothing was restored", "refused"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := NewWorld(t, Options{})
			id := atTheGate(t, w, "restore words "+tc.name)
			start := pointOf(w, id, false)
			tc.set(w)
			if err := restoreCmd(w, w.AsOwner(), id, "start"); err != nil {
				t.Fatal(err)
			}
			w.Settle()
			if w.CN.Restored(start) != 1 {
				t.Fatalf("restore of %s called %d times, want 1", start, w.CN.Restored(start))
			}
			v := w.View(id)
			if v.State != "blocked" || v.Tag != "INFRA" {
				t.Fatalf("the existing rule: a restore that did not answer ok Blocks the card INFRA: %s", v)
			}
			for _, s := range tc.want {
				if !strings.Contains(v.Detail, s) {
					t.Fatalf("the card must say %q: %q", s, v.Detail)
				}
			}
			for _, s := range tc.deny {
				if strings.Contains(v.Detail, s) {
					t.Fatalf("the card must not say %q: %q", s, v.Detail)
				}
			}
			if st := w.Str(`SELECT e.status FROM ao.effects e JOIN ao.cards c ON c.restore_key=e.key WHERE c.id=$1`, id); st != "failed" {
				t.Fatalf("the request stays for Re-run with its effect failed: %q", st)
			}
			if got := w.Int(`SELECT count(*) FROM ao.effects e JOIN ao.cards c ON c.restore_key=e.key WHERE c.id=$1 AND coalesce((e.output->>'ran')::boolean,false)`, id) == 1; got != tc.ran {
				t.Fatalf("the effect records ran=%v, want %v", got, tc.ran)
			}
			w.RequireHealthy("after a restore that did not answer ok")
		})
	}
}
