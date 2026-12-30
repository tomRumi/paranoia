package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// PAR-320 A5: what does not wait for a person keeps its place.
func TestWhatWaitsForNoPersonKeepsItsPlace(t *testing.T) {
	keeps := func(t *testing.T, w *World, id int64, state string) {
		t.Helper()
		if v := w.View(id); v.State != state || !v.Wip {
			t.Fatalf("want %s with the place: %+v", state, v)
		}
	}
	t.Run("CI", func(t *testing.T) {
		w, host, id := ciWorld(t, Options{WipLimit: 1})
		host.CI = "pending"
		implement(t, w, id)
		keeps(t, w, id, "ready")
		next := w.NewCard("next")
		if err := w.Move(next, "build"); err != nil {
			t.Fatal(err)
		}
		w.Drain()
		if v := w.View(next); v.State != "waiting_wip" {
			t.Fatalf("the next card took the place of a card that waits for CI: %+v", v)
		}
		w.RequireHealthy("a card waits for CI")
	})
	t.Run("agent slot", func(t *testing.T) {
		w := NewWorld(t, Options{MaxAgents: 1})
		first, second := w.NewCard("first"), w.NewCard("second")
		w.WalkTo(first, "n3", "running")
		if err := w.Move(second, "build"); err != nil {
			t.Fatal(err)
		}
		w.Drain()
		keeps(t, w, second, "waiting_slot")
		w.RequireHealthy("a card waits for a slot")
	})
	t.Run("agent's gate", func(t *testing.T) {
		w := NewWorld(t, Options{WipLimit: 1})
		id := w.NewCard("proposal")
		w.WalkTo(id, "n7", "running")
		keeps(t, w, id, "running")
		w.RequireHealthy("a reviewer decides a gate")
	})
	t.Run("turn to publish", func(t *testing.T) {
		w, host, a, b := twoApproved(t)
		host.CI = "pending"
		approve(t, w, a, b)
		look(w, a)
		look(w, b)
		if v := w.View(b); !strings.HasPrefix(v.Detail, "Waiting for ") {
			t.Fatalf("the second card: %+v", v)
		}
		keeps(t, w, b, "ready")
		w.RequireHealthy("a card waits for its turn to publish")
	})
}

// An approved card that waits for a place is published when it gets one.
func TestAnApprovedCardThatWaitedForAPlaceIsPublished(t *testing.T) {
	w := NewWorld(t, Options{WipLimit: 1})
	w.CN.Code = &fakes.CodeHost{CI: "success"}
	id := atTheGate(t, w, "approved")
	other := w.NewCard("takes the place")
	w.WalkTo(other, "n8", "running")
	approve(t, w, id)
	if v := w.View(id); v.State != "waiting_wip" || v.Wip {
		t.Fatalf("approved while the place is taken: %+v", v)
	}
	w.RequireHealthy("an approved card waits for a place")
	if err := w.Move(other, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if !w.merged(id) {
		t.Fatalf("not published: %+v", w.View(id))
	}
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND status='done' AND card_id=$1`, id); n != 1 {
		t.Fatalf("publish effects done: %d, want 1", n)
	}
	w.RequireHealthy("after the publish")
}

// PAR-320 A8: a never-alone question stays open until the owner answers it, also while its card waits for a place.
func TestANeverAloneQuestionStaysOpenWhileItsCardWaitsForAPlace(t *testing.T) {
	w := newCheckWorld(t, Options{WipLimit: 1, Graph: variant(t, func(g map[string]any) {
		moves := g["moves"].(map[string]any)
		moves["deputy-owner"] = append(moves["deputy-owner"].([]any), []any{"backlog", "refinement"})
	})})
	w.build()
	ask := func(node string) int64 {
		var id int64
		if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, $3, $3 FROM ao.runs r WHERE r.card_id=$1 AND r.node_id=$2 AND r.status IN ('starting','running') RETURNING id`, w.card, node, "question of "+node).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !w.FL.Finish(w.live(node), fakes.Exit{}) {
			t.Fatal("no run")
		}
		w.see()
		return id
	}
	marked := ask("k1")
	w.X(`UPDATE ao.inbox_items SET never_alone='spending' WHERE id=$1`, marked)
	unmarked := ask("k2")
	w.want("ks", "waiting_owner")
	w.X(`UPDATE ao.cards SET run_position=1 WHERE id=$1`, w.card)
	other := w.NewCard("takes the place")
	if err := w.Move(other, "build"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(other); !v.Wip {
		t.Fatalf("the other card has not got the place: %+v", v)
	}
	asked := w.runsOf(w.card, "k1")
	deputy := Who{Move: "deputy-owner", Actor: int64(w.Int(`SELECT id FROM ao.actors WHERE name='deputy-owner'`))}
	holds := func(when string) {
		t.Helper()
		for _, cmd := range []contract.Command{
			{Kind: "answer_for_owner", Card: w.card, Item: marked, Option: "no", Source: "the goals say so"},
			{Kind: "move", Card: w.card, ToStage: "qa", Reason: "it is done", Asked: true},
			{Kind: "rerun", Card: w.card, Reason: "again", Asked: true},
		} {
			before := w.View(w.card)
			res, err := w.Cmd(deputy, cmd)
			if err == nil && res.Applied {
				t.Fatalf("%s: the deputy-owner's %s was applied: %+v", when, cmd.Kind, res)
			}
			t.Logf("%s, %s refused: %s %v", when, cmd.Kind, res.Message, err)
			if after := w.View(w.card); after != before {
				t.Fatalf("%s: %s changed the card: %+v", when, cmd.Kind, after)
			}
		}
		if st := w.Str(`SELECT status FROM ao.inbox_items WHERE id=$1`, marked); st != "open" {
			t.Fatalf("%s: the marked question is %s", when, st)
		}
		if n := w.runsOf(w.card, "k1"); n != asked || w.live("k1") != "" {
			t.Fatalf("%s: the check that asked started a new run", when)
		}
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: w.card, Item: unmarked, Option: "yes"}); err != nil {
		t.Fatal(err)
	}
	w.see()
	if v := w.View(w.card); v.State != "waiting_wip" || v.Wip {
		t.Fatalf("answered while the place is taken: %+v", v)
	}
	holds("waiting for a place")
	if err := w.Move(other, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(w.card); !v.Wip || v.State != "running" || w.live("k2") == "" {
		t.Fatalf("after the place was freed: %+v", v)
	}
	holds("with the place again")
	w.pass("k2")
	w.want("ks", "waiting_owner")
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: w.card, Item: marked, Option: "no"}); err != nil {
		t.Fatal(err)
	}
	w.see()
	w.pass("k1")
	w.wantPast()
}

// PAR-320: a stopped at Publish with the turn and waits for a place; b has the only place and comes to Publish. Neither may wait for the other.
func TestTheTurnToPublishAndAPlaceMakeNoCircle(t *testing.T) {
	w := NewWorld(t, Options{WipLimit: 1, MaxAgents: 4})
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	a, b := atTheGate(t, w, "first"), atTheGate(t, w, "second")
	host.CI = "pending"
	approve(t, w, a)
	look(w, a)
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: a, ToStage: "blocked", Reason: "stuck"}); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	x := w.NewCard("x")
	if err := w.Move(x, "build"); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: a, Reason: "again"}); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	w.X(`UPDATE ao.cards SET priority='high' WHERE id=$1`, b)
	approve(t, w, b)
	if v := w.View(a); v.State != "waiting_wip" || !w.View(x).Wip {
		t.Fatalf("a must wait for the place x holds: %+v", v)
	}
	host.CI = "success"
	if err := w.Move(x, "backlog"); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		w.Drain()
		look(w, b)
		look(w, a)
	}
	if !w.merged(b) {
		t.Fatalf("circle: a %+v, b %+v", w.View(a), w.View(b))
	}
}
