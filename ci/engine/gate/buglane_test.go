package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-81: what QA or the owner sends back goes to Implement, under the proposal that is already approved; Check result, the Build gate and QA run again on the new work.

func runsAt(w *World, card int64, node string) int {
	return w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id=$2`, card, node)
}

func reportBug(w *World, card int64) {
	w.T.Helper()
	w.GiveEvidence(card, EvReport)
	w.Finish(card, fakes.Exit{Result: PassResult("bug")})
	w.Settle()
}

func wantAtImplement(w *World, card int64) {
	w.T.Helper()
	if v := w.View(card); v.Node != "n8" || v.Stage != "build" || v.State != "running" || !v.Wip {
		w.T.Fatalf("want a run of Implement in Build, holding a slot: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.cards WHERE wip_held`); n != 1 {
		w.T.Fatalf("%d slots are held for one card", n)
	}
}

func TestABugFromQAGoesStraightToImplement(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("bug lane")
	w.WalkTo(id, "n13", "running")
	for _, n := range []string{"n6", "n7", "n8"} { // the first entry through the stage: a proposal and its review
		if got := runsAt(w, id, n); got != 1 {
			t.Fatalf("first entry into Build: %d runs at %s, want 1", got, n)
		}
	}
	reportBug(w, id)
	wantAtImplement(w, id)
	w.WalkTo(id, "n15", "waiting_gate")
	for n, want := range map[string]int{"n6": 1, "n7": 1, "n8": 2, "n10": 2, "n13": 2} {
		if got := runsAt(w, id, n); got != want {
			t.Errorf("%d runs at %s after the bug, want %d", got, n, want)
		}
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n11' AND chosen='approve'`, id); n != 2 {
		t.Errorf("the Build gate was passed %d times, want 2", n)
	}
}

func TestASendBackAtPublishGoesToImplementWithTheOwnersWords(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("publish send-back")
	w.WalkTo(id, "n15", "waiting_gate")
	words := "the button is still under the logo THE-END"
	v := w.View(id)
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: words}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	wantAtImplement(w, id)

	var key, uid string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT r.run_key, c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE c.id=$1 ORDER BY r.id DESC LIMIT 1`, id).Scan(&key, &uid); err != nil {
		t.Fatal(err)
	}
	dbtest.RecordPlan(t, w.Ctx, w.Pool, key)
	files, err := (&render.Renderer{Pool: w.Pool}).Render(w.Ctx, contract.WakeSpec{RunKey: key, CardUID: uid})
	if err != nil {
		t.Fatal(err)
	}
	if h := string(files["inbox/history.md"]); !strings.Contains(h, words) {
		t.Errorf("the engineer does not read the owner's words:\n%s", h)
	}

	w.WalkTo(id, "n15", "waiting_gate")
	for n, want := range map[string]int{"n6": 1, "n7": 1, "n8": 2, "n10": 2, "n13": 2} {
		if got := runsAt(w, id, n); got != want {
			t.Errorf("%d runs at %s after the send-back, want %d", got, n, want)
		}
	}
}

// The owner may place a card by hand straight into QA: no proposal is made or approved for it, a bug sends it to Implement, and that is a healthy card (the owner's choice of
// 2026-12-23: its result is still reviewed and tested after every change).
func TestACardPlacedByHandIntoQAIsHealthyAfterABug(t *testing.T) {
	dbtest.Parallel(t)
	for _, blocked := range []bool{false, true} {
		name := "straight"
		if blocked {
			name = "over Blocked"
		}
		t.Run(name, func(t *testing.T) {
			w := NewWorld(t, Options{})
			w.CheckEvery = true
			id := w.NewCard("by hand " + name)
			if err := w.Move(id, "qa"); err != nil {
				t.Fatal(err)
			}
			w.Settle()
			if blocked {
				for _, to := range []string{"blocked", "qa"} {
					if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: to, Reason: "look again"}); err != nil {
						t.Fatalf("to %s: %v", to, err)
					}
					w.Settle()
				}
			}
			if v := w.View(id); v.Node != "n13" || v.State != "running" {
				t.Fatalf("want the tester's run: %s", v)
			}
			reportBug(w, id)
			wantAtImplement(w, id)
			if n := runsAt(w, id, "n6"); n != 0 {
				t.Errorf("%d proposals for a card that was placed into QA", n)
			}
			w.WalkTo(id, "", "done")
		})
	}
}

// What the exception does not cover: a card that came through Build, or that entered it at its start after all, is past the proposal gate only with an approval.
func TestAMissingProposalApprovalIsStillAViolation(t *testing.T) {
	dbtest.Parallel(t)
	cases := map[string]func(w *World, id int64){
		"came through Build": func(w *World, id int64) {
			w.WalkTo(id, "n13", "running")
			reportBug(w, id)
		},
		"placed into QA, then back to the start of Build": func(w *World, id int64) {
			if err := w.Move(id, "qa"); err != nil {
				w.T.Fatal(err)
			}
			w.Settle()
			if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: "build", Reason: "propose it after all"}); err != nil {
				w.T.Fatal(err)
			}
			w.WalkTo(id, "n8", "running")
		},
		"placed into QA, back to Refinement, then into Build on its own": func(w *World, id int64) {
			if err := w.Move(id, "qa"); err != nil {
				w.T.Fatal(err)
			}
			w.Settle()
			if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: "refinement", Reason: "scope it after all"}); err != nil {
				w.T.Fatal(err)
			}
			w.WalkTo(id, "n8", "running")
		},
	}
	for name, walk := range cases {
		t.Run(name, func(t *testing.T) {
			w := NewWorld(t, Options{})
			id := w.NewCard(name)
			walk(w, id)
			w.RequireHealthy("before the approval is lost")
			w.X(`UPDATE ao.decisions SET status='superseded' WHERE card_id=$1 AND gate_node_id='n7'`, id)
			for _, v := range w.Check() {
				if strings.Contains(v.String(), "gate-needs-approval") {
					return
				}
			}
			t.Errorf("a card at %s without the approval of n7 passes the invariants", w.View(id).Node)
		})
	}
}
