package gate

// Cards that change the same place do not run side by side (PAR-298): the wait, the owner's start, and the merge-only check.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

func placesWorld(t *testing.T) (*World, *fakes.CodeHost) {
	t.Helper()
	w := NewWorld(t, Options{WipLimit: 9, MaxAgents: 9})
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	return w, host
}

// naming walks a new card to the step before building and hands in these places there.
func naming(t *testing.T, w *World, title string, places ...string) int64 {
	t.Helper()
	return namingAt(t, w, "n6", title, places...)
}

func namingAt(t *testing.T, w *World, node, title string, places ...string) int64 {
	t.Helper()
	id := w.NewCard(title)
	w.WalkTo(id, node, "running")
	res := PassResult(verdictAt[node])
	if places != nil {
		list, err := json.Marshal(places)
		if err != nil {
			t.Fatal(err)
		}
		res = strings.TrimSuffix(res, "}") + `,"places":` + string(list) + "}"
	}
	w.GiveEvidence(id, EvReport)
	if !w.Finish(id, fakes.Exit{Result: res}) {
		t.Fatalf("no run to finish: %+v", w.View(id))
	}
	return id
}

// onward takes the card from there until it builds or waits for another card.
func onward(t *testing.T, w *World, id int64) View {
	t.Helper()
	for range 20 {
		w.Settle()
		v := w.View(id)
		switch {
		case v.Node == "n8" && v.State == "running", v.State == "ready" && strings.HasPrefix(v.Detail, "Waits for "):
			return v
		case v.State == "running":
			w.FinishGolden(id)
		case v.State == "waiting_gate":
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("stuck: %v", v)
		}
	}
	t.Fatalf("neither building nor waiting: %v", w.View(id))
	return View{}
}

func builds(t *testing.T, w *World, id int64) {
	t.Helper()
	if v := onward(t, w, id); v.State != "running" {
		t.Fatalf("waits and should build: %v %s", v, w.Str(`SELECT coalesce(places::text,'') || ' due ' || coalesce((due_at-now())::text,'') FROM ao.cards WHERE id=$1`, id))
	}
}

func waits(t *testing.T, w *World, id int64, words string) {
	t.Helper()
	if v := onward(t, w, id); v.State != "ready" || v.Detail != words || v.Wip {
		t.Fatalf("want %q without a WIP place: %v", words, v)
	}
}

func placesHistory(w *World, id int64, action string) string {
	return w.Str(`SELECT coalesce(string_agg(h.summary || ' [' || coalesce(a.name,'') || ']', ' | ' ORDER BY h.id), '') FROM ao.history h LEFT JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND h.action=$2`, id, action)
}

// A1, A2, A3, A6: the second card waits and names the first; a third that changes another part of the file builds; the waiting one starts by itself once the first is merged.
func TestCardsThatChangeTheSamePlaceRunOneAfterTheOther(t *testing.T) {
	dbtest.Parallel(t)
	w, host := placesWorld(t)
	a := naming(t, w, "first", "a.go:1-5", "b.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go:3-4")
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	c := naming(t, w, "third", "a.go:40-41")
	builds(t, w, c)
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND mode='rw'`, b); n != 0 {
		t.Fatalf("the engineer of the waiting card ran %d times", n)
	}
	look(w, b)
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	if h := placesHistory(w, b, "places.waits"); strings.Count(h, "Waits for") != 1 {
		t.Fatalf("history: %s", h)
	}
	w.RequireHealthy("while a card waits")

	implement(t, w, a)
	w.WalkTo(a, "n13", "running")
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	// CI holds the publish: the first card is still in work after the owner's approval
	d := naming(t, w, "fourth", "a.go:1") // the second card starts once the first waits at the gate: name lines it leaves alone
	w.WalkTo(a, "n15", "waiting_gate")
	host.CI = "pending"
	approve(t, w, a)
	waitsUnsettled(t, w, d, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	host.CI = "success"
	look(w, a)
	w.Settle()
	if !w.merged(a) {
		t.Fatalf("not merged: %v", w.View(a))
	}
	// no look() here: the merge itself wakes the waiting card
	builds(t, w, d)
}

// A card sent back to the Backlog leaves the work, and the card that waits for it starts by itself.
func TestAWaitedForCardThatLeavesTheWorkLetsTheOtherStart(t *testing.T) {
	dbtest.Parallel(t)
	w, _ := placesWorld(t)
	a := naming(t, w, "first", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go:3")
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	if err := w.Move(a, "backlog"); err != nil {
		t.Fatal(err)
	}
	builds(t, w, b) // no look(): leaving the work wakes the waiting card
}

// waitsUnsettled is waits for a project where a card asks CI every 15 s, which Settle never gets past.
func waitsUnsettled(t *testing.T, w *World, id int64, words string) {
	t.Helper()
	for range 20 {
		w.Drain()
		switch v := w.View(id); {
		case v.State == "ready" && v.Detail == words:
			return
		case v.State == "running" && v.Node != "n8":
			w.FinishGolden(id)
		case v.State == "waiting_gate":
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("want %q: %v", words, v)
		}
	}
	t.Fatalf("want %q: %v", words, w.View(id))
}

// written is a project whose first card has written and is checked, and whose second card waits for it.
func written(t *testing.T) (w *World, host *fakes.CodeHost, a, b int64, words string) {
	t.Helper()
	w, host = placesWorld(t)
	a = naming(t, w, "first", "a.go")
	builds(t, w, a)
	implement(t, w, a)
	w.WalkTo(a, "n10", "running")
	b = naming(t, w, "second", "a.go:3")
	words = "Waits for " + cardKeyOf(w, a) + ": both change a.go"
	waits(t, w, b, words)
	return w, host, a, b, words
}

// asks has the card's live run ask the owner and end its turn.
func asks(t *testing.T, w *World, id int64) int64 {
	t.Helper()
	item := w.Ask(id, "May I delete the old table?", `["yes","no"]`)
	if !w.Finish(id, fakes.Exit{}) {
		t.Fatalf("no run to end: %v", w.View(id))
	}
	w.Settle()
	if v := w.View(id); v.State != "waiting_owner" {
		t.Fatalf("not parked: %v", v)
	}
	return item
}

func command(t *testing.T, w *World, c contract.Command) {
	t.Helper()
	if res, err := w.Cmd(w.AsOwner(), c); err != nil || !res.Applied {
		t.Fatalf("%s: %+v %v", c.Kind, res, err)
	}
}

// startsAtOnce: the card starts without look(), long before the 5-minute one.
func startsAtOnce(t *testing.T, w *World, id int64, since time.Duration) {
	t.Helper()
	builds(t, w, id)
	if d := w.Clock - since; d >= 5*time.Minute {
		t.Fatalf("started only after %s", d)
	}
}

// PAR-317 A1, A3: a card that waits for a person holds no other card back, and the card that waited for it starts at once.
func TestACardThatWaitsForAPersonHoldsNoOtherBack(t *testing.T) {
	dbtest.Parallel(t)
	for name, park := range map[string]func(t *testing.T, w *World, a int64){
		"at the owner's gate": func(t *testing.T, w *World, a int64) { w.WalkTo(a, "n15", "waiting_gate") },
		"with a question":     func(t *testing.T, w *World, a int64) { asks(t, w, a) },
		"Blocked": func(t *testing.T, w *World, a int64) {
			w.Finish(a, fakes.Exit{Code: 15})
			w.Settle()
		},
		"cancelled": func(t *testing.T, w *World, a int64) { command(t, w, contract.Command{Kind: "cancel", Card: a}) },
		"before Done without criteria": func(t *testing.T, w *World, a int64) {
			// a move to Done needs the publish gate passed: approved, the publish still waiting for CI
			w.WalkTo(a, "n15", "waiting_gate")
			w.CN.Code.CI = "pending"
			approve(t, w, a)
			w.X(`DELETE FROM ao.card_criteria WHERE card=$1`, a)
			command(t, w, contract.Command{Kind: "move", Card: a, ToStage: "done", Reason: "done by hand"})
			w.Settle()
		},
	} {
		t.Run(name, func(t *testing.T) {
			dbtest.Parallel(t)
			w, _, a, b, _ := written(t)
			since := w.Clock
			park(t, w, a)
			if v := w.View(a); v.State != "waiting_gate" && v.State != "waiting_owner" && v.State != "blocked" {
				t.Fatalf("the first card is not parked: %v", v)
			}
			startsAtOnce(t, w, b, since)
			w.RequireHealthy("beside a parked card")
		})
	}
}

// PAR-317 A1, A3: the same for a Checks step that asks the owner; while one of its checks still runs, the card is in work.
func TestACheckThatAsksTheOwnerHoldsNoOtherBack(t *testing.T) {
	dbtest.Parallel(t)
	w := newCheckWorld(t, Options{WipLimit: 9})
	w.CN.Code = &fakes.CodeHost{CI: "success", Branch: map[string][]string{cardKeyOf(w.World, w.card): {"a.go"}}}
	w.build()
	b := namingAt(t, w.World, "n3", "second", "a.go")
	words := "Waits for " + cardKeyOf(w.World, w.card) + ": both change a.go"
	waits(t, w.World, b, words)
	ask := func(node string) {
		w.X(`INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'a question', 'a question' FROM ao.runs r WHERE r.card_id=$1 AND r.node_id=$2 AND r.status IN ('starting','running')`, w.card, node)
		if !w.FL.Finish(w.live(node), fakes.Exit{}) {
			t.Fatal("no run")
		}
		w.see()
	}
	ask("k1")
	w.want("ks", "running")
	look(w.World, b)
	waits(t, w.World, b, words)
	since := w.Clock
	ask("k2")
	w.want("ks", "waiting_owner")
	startsAtOnce(t, w.World, b, since)
}

// PAR-317 A2: a card that waits for an agent, CI, a slot or its turn to publish is still in work.
func TestACardThatWaitsForNoPersonStillHolds(t *testing.T) {
	dbtest.Parallel(t)
	still := func(t *testing.T, w *World, a, b int64, words, state, detail string) {
		t.Helper()
		if v := w.View(a); v.State != state || !strings.Contains(v.Detail, detail) {
			t.Fatalf("the first card: %v, want %s %q", v, state, detail)
		}
		look(w, b)
		if v := w.View(b); v.State != "ready" || v.Detail != words || v.Wip {
			t.Fatalf("the second card: %v, want %q", v, words)
		}
	}
	t.Run("an agent decides", func(t *testing.T) {
		dbtest.Parallel(t)
		w, _, a, b, words := written(t)
		still(t, w, a, b, words, "running", "")
	})
	t.Run("CI", func(t *testing.T) {
		dbtest.Parallel(t)
		w, host := placesWorld(t)
		a := naming(t, w, "first", "a.go")
		builds(t, w, a)
		b := naming(t, w, "second", "a.go")
		host.CI = "pending"
		implement(t, w, a)
		words := "Waits for " + cardKeyOf(w, a) + ": both change a.go"
		waitsUnsettled(t, w, b, words)
		still(t, w, a, b, words, "ready", "Waiting for the checks")
	})
	t.Run("a slot", func(t *testing.T) {
		dbtest.Parallel(t)
		w, _ := placesWorld(t)
		a := naming(t, w, "first", "a.go")
		builds(t, w, a)
		b := naming(t, w, "second", "a.go")
		words := "Waits for " + cardKeyOf(w, a) + ": both change a.go"
		waits(t, w, b, words)
		other := naming(t, w, "takes the slot", "z.go")
		builds(t, w, other)
		w.X(`UPDATE ao.projects SET max_agents=1`)
		implement(t, w, a)
		still(t, w, a, b, words, "waiting_slot", "")
	})
	t.Run("its turn to publish", func(t *testing.T) {
		dbtest.Parallel(t)
		w, host := placesWorld(t)
		ahead := atTheGate(t, w, "ahead")
		a := naming(t, w, "first", "a.go")
		builds(t, w, a)
		b := naming(t, w, "second", "a.go")
		w.WalkTo(a, "n15", "waiting_gate")
		host.CI = "pending"
		approve(t, w, ahead, a)
		words := "Waits for " + cardKeyOf(w, a) + ": both change a.go"
		waitsUnsettled(t, w, b, words)
		still(t, w, a, b, words, "ready", "to be published")
	})
}

// PAR-317 A4: the answer lets the parked card go on beside the card that started meanwhile.
func TestAnAnsweredCardGoesOnBesideTheCardThatStarted(t *testing.T) {
	dbtest.Parallel(t)
	for _, how := range []string{"a question", "Blocked"} {
		t.Run(how, func(t *testing.T) {
			dbtest.Parallel(t)
			w, _, a, b, _ := written(t)
			var answer contract.Command
			if how == "a question" {
				item := asks(t, w, a)
				answer = contract.Command{Kind: "answer", Card: a, Item: item, Option: "yes"}
			} else {
				command(t, w, contract.Command{Kind: "cancel", Card: a})
				answer = contract.Command{Kind: "rerun", Card: a, Node: w.View(a).Node}
			}
			builds(t, w, b)
			command(t, w, answer)
			w.Settle()
			if v := w.View(a); v.State != "running" {
				t.Fatalf("the answered card does not go on: %v", v)
			}
			if v := w.View(b); v.State != "running" {
				t.Fatalf("the card that started is held: %v", v)
			}
		})
	}
}

// PAR-317 A4: what the other card merged meanwhile is settled where main is brought in, in no review round.
func TestAConflictAfterParkingUsesNoReviewRound(t *testing.T) {
	dbtest.Parallel(t)
	w, host, a, b, _ := written(t)
	w.WalkTo(a, "n15", "waiting_gate")
	builds(t, w, b)
	implement(t, w, b)
	w.WalkTo(b, "n15", "waiting_gate")
	approve(t, w, b)
	w.Settle()
	if !w.merged(b) {
		t.Fatalf("not merged: %v", w.View(b))
	}
	host.Conflict = []string{"a.go"}
	approve(t, w, a)
	w.Settle()
	if v := w.View(a); v.Node != "n8" || v.State != "running" || v.Rounds != `{"@conflict": 1}` {
		t.Fatalf("the parked card: %v", v)
	}
}

// PAR-317 A5: in no order of parking, answering and starting do two cards wait for each other: the invariant holds after every step and every card is merged in the end.
func TestNoOrderOfParkingAnsweringAndStartingMakesTwoCardsWait(t *testing.T) {
	dbtest.Parallel(t)
	for _, order := range [][]string{
		{"park", "answer", "start"},
		{"park", "start", "answer"},
		{"start", "park", "answer"},
		{"start", "park", "answer", "park", "answer"},
		{"start", "park", "park", "answer", "answer"},
		{"park", "answer", "start", "park", "answer"},
	} {
		t.Run(strings.Join(order, "_"), func(t *testing.T) {
			dbtest.Parallel(t)
			w, _ := placesWorld(t)
			w.CheckEvery = true
			var cards []int64
			for _, title := range []string{"first", "second", "third"} {
				id := naming(t, w, title, "a.go")
				onward(t, w, id)
				cards = append(cards, id)
			}
			asked := map[int64]int64{} // card -> open question
			for _, step := range order {
				switch step {
				case "park": // the oldest card that builds asks the owner
					i := slices.IndexFunc(cards, func(id int64) bool { return w.View(id).State == "running" })
					if i < 0 {
						t.Fatalf("%s: no card builds", step)
					}
					asked[cards[i]] = asks(t, w, cards[i])
				case "answer":
					i := slices.IndexFunc(cards, func(id int64) bool { return asked[id] != 0 })
					command(t, w, contract.Command{Kind: "answer", Card: cards[i], Item: asked[cards[i]], Option: "yes"})
					delete(asked, cards[i])
				case "start": // the owner starts the youngest card that waits
					i := len(cards) - 1
					for i >= 0 && !strings.HasPrefix(w.View(cards[i]).Detail, "Waits for ") {
						i--
					}
					if i < 0 {
						t.Fatalf("%s: no card waits", step)
					}
					var s contract.PlacesState
					if err := json.Unmarshal([]byte(w.Str(`SELECT places::text FROM ao.cards WHERE id=$1`, cards[i])), &s); err != nil {
						t.Fatal(err)
					}
					command(t, w, contract.Command{Kind: "start_anyway", Card: cards[i], Option: engine.WaitsFor(s.Waiting), Placement: s.Placement})
				}
				w.Settle()
				w.RequireHealthy("after " + step)
			}
			for range 60 {
				left := 0
				for _, id := range cards {
					if w.merged(id) {
						continue
					}
					left++
					switch v := w.View(id); v.State {
					case "running":
						w.FinishGolden(id)
						w.Drain()
					case "waiting_gate":
						approve(t, w, id)
					case "ready":
						look(w, id)
					default:
						t.Fatalf("stuck: %v", v)
					}
					w.RequireHealthy("on the way to merge")
				}
				if left == 0 {
					return
				}
			}
			t.Fatalf("not all merged: %v / %v / %v", w.View(cards[0]), w.View(cards[1]), w.View(cards[2]))
		})
	}
}

// PAR-317: a card that parks or comes back while git compares another one is compared again.
func TestParkingAndComingBackDuringAComparison(t *testing.T) {
	dbtest.Parallel(t)
	w, _ := placesWorld(t)
	git := &duringCompare{Connector: w.CN}
	w.Br = git
	w.Restart()
	a := naming(t, w, "first", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go")
	words := "Waits for " + cardKeyOf(w, a) + ": both change a.go"
	waits(t, w, b, words)
	ran := 0
	git.then = func() {
		command(t, w, contract.Command{Kind: "cancel", Card: a})
		ran++
	}
	look(w, b)
	builds(t, w, b)

	command(t, w, contract.Command{Kind: "rerun", Card: a, Node: w.View(a).Node})
	w.Settle()
	item := asks(t, w, a)
	c := naming(t, w, "third", "a.go")
	git.then = func() {
		command(t, w, contract.Command{Kind: "answer", Card: a, Item: item, Option: "yes"})
		ran++
	}
	if v := onward(t, w, c); v.State != "ready" || !strings.Contains(v.Detail, cardKeyOf(w, a)+": both change a.go") {
		t.Fatalf("the card that was compared while the other came back: %v", v)
	}
	if ran != 2 {
		t.Fatalf("%d comparisons ran", ran)
	}
}

// A1: a card in work whose places are not known counts with what its branch changed.
func TestACardInWorkThatNamedNothingIsCompared(t *testing.T) {
	dbtest.Parallel(t)
	w, host := placesWorld(t)
	a := naming(t, w, "names nothing")
	builds(t, w, a)
	implement(t, w, a)
	host.Branch = map[string][]string{cardKeyOf(w, a): {"a.go"}}
	b := naming(t, w, "names a file", "a.go")
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
}

type duringCompare struct {
	*fakes.Connector
	then func()
}

func (d *duringCompare) Compare(ctx context.Context, slug string, cards []contract.CardPlaces) (contract.Comparison, error) {
	out, err := d.Connector.Compare(ctx, slug, cards)
	if f := d.then; f != nil {
		d.then = nil
		f()
	}
	return out, err
}

// A5: a press while the card is being compared stands.
func TestTheOwnersStartDuringAComparisonStands(t *testing.T) {
	dbtest.Parallel(t)
	w, _ := placesWorld(t)
	git := &duringCompare{Connector: w.CN}
	w.Br = git
	w.Restart()
	a := naming(t, w, "first", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go")
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	cmd := contract.Command{Kind: "start_anyway", Card: b, Option: cardKeyOf(w, a), Placement: w.View(b).Placement}
	pressed := false
	git.then = func() {
		if res, err := w.Cmd(w.AsOwner(), cmd); err != nil || !res.Applied {
			t.Errorf("the press: %+v %v", res, err)
		}
		pressed = true
	}
	look(w, b)
	builds(t, w, b)
	if !pressed {
		t.Fatal("no comparison ran")
	}
}

// ownCheck replaces the build gate by the step n11 with a run of its own, as the workflow editor allows.
func ownCheck(w *World) {
	w.X(`ALTER TABLE ao.workflow_versions DISABLE TRIGGER USER`)
	w.X(`UPDATE ao.projects SET review_rounds=9`)
	w.X(`UPDATE ao.workflow_versions SET graph = jsonb_set(jsonb_set(graph, '{nodes}', (SELECT jsonb_agg(CASE WHEN n->>'id'='n11' THEN jsonb_set(n #- '{cfg,consumes}','{cfg,evidence}','[]') ELSE n END) FROM jsonb_array_elements(graph->'nodes') n WHERE n->>'id'<>'n10')),
		'{edges}', (SELECT jsonb_agg(CASE WHEN e->>'to'='n10' THEN jsonb_set(e,'{to}','"n11"') ELSE e END) FROM jsonb_array_elements(graph->'edges') e WHERE e->>'from'<>'n10'))`)
	w.Restart()
}

// A9: a check that passed a commit and later refused the same one checks it in full.
func TestACheckThatRefusedTheCommitSinceChecksItInFull(t *testing.T) {
	dbtest.Parallel(t)
	w, host := placesWorld(t)
	ownCheck(w)
	id := w.NewCard("own run")
	reach := func(node string) {
		t.Helper()
		for range 60 {
			w.Settle()
			v := w.View(id)
			switch {
			case v.Node == node && (v.State == "running" || v.State == "waiting_gate"):
				return
			case v.State == "idle":
				w.Move(id, "refinement")
			case v.State == "running" && v.Node == "n11":
				for _, it := range append(evidenceAfter["n10"], evidenceAfter["n8"]...) {
					w.GiveEvidence(id, it)
				}
				w.Finish(id, fakes.Exit{Result: PassResult("approve")})
			case v.State == "running":
				w.FinishGolden(id)
			case v.State == "waiting_gate":
				if err := w.ApproveGate(id); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("stuck: %v", v)
			}
		}
		t.Fatalf("never at %s: %v", node, w.View(id))
	}
	reach("n15")
	v := w.View(id)
	if res, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "no"}); err != nil || !res.Applied {
		t.Fatalf("send back: %+v %v", res, err)
	}
	reach("n11")
	w.Finish(id, fakes.Exit{Result: PassResult("send_back")})
	w.Settle()
	host.Conflict = []string{"a.go"}
	implement(t, w, id)
	look(w, id)
	w.Settle()
	host.Conflict, host.Moved = nil, "merged-1"
	implement(t, w, id)
	look(w, id)
	reach("n11")
	if got := brief(t, w, id); strings.Contains(got, lookAtMerge) {
		t.Fatalf("asked for the merge only:\n%s", got)
	}
}

// A card that is blocked keeps no promise to start by itself.
func TestAWaitingCardMovedToBlockedIsNotWaiting(t *testing.T) {
	dbtest.Parallel(t)
	w, _ := placesWorld(t)
	a := naming(t, w, "first", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go")
	waits(t, w, b, "Waits for "+cardKeyOf(w, a)+": both change a.go")
	if res, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: b, ToStage: "blocked", Reason: "stop"}); err != nil || !res.Applied {
		t.Fatalf("move: %+v %v", res, err)
	}
	if v := w.View(b); v.State == "ready" {
		t.Fatalf("the page would still offer the start: %v", v)
	}
}

// A4: a file of the project's shared lists makes no card wait.
func TestSharedListsMakeNoCardWait(t *testing.T) {
	dbtest.Parallel(t)
	w, _ := placesWorld(t)
	w.X(`UPDATE ao.projects SET shared_places=E'ci/features.yaml\ndocs/\n*.sum' WHERE slug=$1`, Project)
	a := naming(t, w, "first", "ci/features.yaml", "docs/a.md", "go.sum", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "ci/features.yaml", "docs/a.md", "go.sum")
	builds(t, w, b)
	c := naming(t, w, "third", "go.sum", "a.go")
	waits(t, w, c, "Waits for "+cardKeyOf(w, a)+": both change a.go")
}

// A5, A13: only the owner starts a waiting card anyway, bound to the cards the page showed.
func TestOnlyTheOwnerStartsAWaitingCardAnyway(t *testing.T) {
	dbtest.Parallel(t)
	w, _ := placesWorld(t)
	a := naming(t, w, "first", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go")
	words := "Waits for " + cardKeyOf(w, a) + ": both change a.go"
	waits(t, w, b, words)
	v := w.View(b)
	cmd := contract.Command{Kind: "start_anyway", Card: b, Option: cardKeyOf(w, a), Placement: v.Placement}

	deputy, agent := w.AsOwner(), w.AsOwner()
	deputy.Move, deputy.Decider = "deputy-owner", false
	agent.Move, agent.Decider = "agent", false
	for who, as := range map[string]Who{"a signed-in user who may not decide": w.AsMember(), "the deputy-owner": deputy, "an agent's role": agent} {
		res, err := w.Cmd(as, cmd)
		if rf, ok := err.(contract.Refusal); !ok || rf.Code != 403 || res.Applied {
			t.Fatalf("%s: %+v %v, want 403", who, res, err)
		}
		waits(t, w, b, words)
	}
	other := cmd
	other.Option = "SW-999"
	if res, _ := w.Cmd(w.AsOwner(), other); res.Applied {
		t.Fatalf("a page that showed another card: %+v %v", res, nil)
	}
	waits(t, w, b, words)

	if res, err := w.Cmd(w.AsOwner(), cmd); err != nil || !res.Applied {
		t.Fatalf("the owner: %+v %v", res, err)
	}
	builds(t, w, b)
	if h := placesHistory(w, b, "places.anyway"); h != "Started anyway, without waiting for "+cardKeyOf(w, a)+": both change a.go [gate-owner]" {
		t.Fatalf("history: %q", h)
	}
}

// A7, A12: places that are not known, or are folders, hold no card back and the card keeps why.
func TestPlacesThatAreNotKnownHoldNoCardBack(t *testing.T) {
	dbtest.Parallel(t)
	w, host := placesWorld(t)
	host.Folders = []string{"pkg"}
	a := naming(t, w, "folder", "pkg")
	builds(t, w, a)
	b := naming(t, w, "below it", "pkg/b.go")
	builds(t, w, b)
	if got := w.Str(`SELECT places->>'folders' FROM ao.cards WHERE id=$1`, a); got != `["pkg"]` {
		t.Fatalf("folders of the first card: %s", got)
	}
	c := naming(t, w, "names nothing")
	builds(t, w, c)
	if got := w.Str(`SELECT places->>'passed' FROM ao.cards WHERE id=$1`, c); got != contract.PlacesUnknown {
		t.Fatalf("passed: %q", got)
	}
}

func TestAGitThatCannotCompareHoldsNoCardBack(t *testing.T) {
	dbtest.Parallel(t)
	w, host := placesWorld(t)
	host.CompareErr = fmt.Errorf("git: the repository is locked")
	a := naming(t, w, "first", "a.go")
	builds(t, w, a)
	b := naming(t, w, "second", "a.go")
	builds(t, w, b)
	if h := placesHistory(w, b, "places.failed"); !strings.Contains(h, "the repository is locked") {
		t.Fatalf("history: %q", h)
	}
}

// brief is what the live run of the card is told.
func brief(t *testing.T, w *World, id int64) string {
	t.Helper()
	v := w.View(id)
	if v.State != "running" {
		t.Fatalf("no live run: %v", v)
	}
	var key, uid string
	if err := w.Pool.QueryRow(context.Background(), `SELECT r.run_key, c.uid FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 1`, id).Scan(&key, &uid); err != nil {
		t.Fatal(err)
	}
	dbtest.RecordPlan(t, w.Ctx, w.Pool, key)
	files, err := (&render.Renderer{Pool: w.Pool}).Render(w.Ctx, contract.WakeSpec{RunKey: key, CardUID: uid})
	if err != nil {
		t.Fatal(err)
	}
	return string(files["inbox/ready.md"]) + string(files["inbox/delta.md"])
}

const lookAtMerge = "## Look at the merge only"

// sentBackFromPublish is a card that passed every step, was approved, and came back to the engineer from its publish.
func sentBackFromPublish(t *testing.T, w *World, host *fakes.CodeHost) int64 {
	t.Helper()
	id := atTheGate(t, w, "passed every step")
	host.Conflict = []string{"a.go"}
	approve(t, w, id)
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("the conflict did not send the card to the engineer: %v", v)
	}
	host.Conflict = nil
	return id
}

// review takes the card from the engineer to its first check after the look at the checks, and returns that step's brief.
func review(t *testing.T, w *World, id int64) string {
	t.Helper()
	implement(t, w, id)
	for range 10 {
		w.Settle()
		if v := w.View(id); v.State == "running" && v.Node != "n8" {
			return brief(t, w, id)
		}
		look(w, id)
	}
	t.Fatalf("no check ran: %v", w.View(id))
	return ""
}

// A8: after a send-back for a conflict alone the checks are told to look at the merge only, and the card says so.
func TestAfterAConflictTheCheckLooksAtTheMergeOnly(t *testing.T) {
	dbtest.Parallel(t)
	w, host := placesWorld(t)
	host.Hand = "a.go: both sides kept"
	id := sentBackFromPublish(t, w, host)
	host.Moved = "merged-1"
	got := review(t, w, id)
	if !strings.Contains(got, lookAtMerge) || !strings.Contains(got, "a.go: both sides kept") {
		t.Fatalf("the brief does not ask for the merge only:\n%s", got)
	}
	if h := placesHistory(w, id, "connector.merge_only"); !strings.Contains(h, contract.MergeOnlyTitle) {
		t.Fatalf("history: %q", h)
	}
	if n := w.Int(`SELECT count(*) FROM ao.evidence WHERE card_id=$1 AND title LIKE $2`, id, contract.MergeOnlyTitle+"%"); n != 1 {
		t.Fatalf("%d evidence items on the card", n)
	}
}

// A9: any other reason to come back asks for the full check.
func TestOnlyAConflictAskForTheMergeAlone(t *testing.T) {
	dbtest.Parallel(t)
	full := func(t *testing.T, got string) {
		t.Helper()
		if strings.Contains(got, lookAtMerge) {
			t.Fatalf("asked for the merge only:\n%s", got)
		}
	}
	for _, how := range []string{"the owner", "a move by hand", "red CI", "a send-back after the conflict", "a check's send-back", "not only a merge", "no commit follows"} {
		t.Run(how, func(t *testing.T) {
			dbtest.Parallel(t)
			w, host := placesWorld(t)
			switch how {
			case "the owner":
				id := atTheGate(t, w, how)
				v := w.View(id)
				if res, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "not this way"}); err != nil || !res.Applied {
					t.Fatalf("send back: %+v %v", res, err)
				}
				w.Settle()
				host.Moved = "merged-1"
				full(t, review(t, w, id))
			case "a move by hand":
				id := atTheGate(t, w, how)
				if err := w.Move(id, "build"); err != nil {
					t.Fatal(err)
				}
				w.Settle()
				host.Moved = "merged-1"
				full(t, review(t, w, id))
			case "red CI":
				id := sentBackFromPublish(t, w, host)
				host.Moved, host.CI = "merged-1", "failure"
				implement(t, w, id)
				w.Settle()
				look(w, id)
				host.CI = "success"
				full(t, review(t, w, id))
			case "a send-back after the conflict":
				id := sentBackFromPublish(t, w, host)
				host.Moved = "merged-1"
				if got := review(t, w, id); !strings.Contains(got, lookAtMerge) {
					t.Fatalf("the first look is the merge:\n%s", got)
				}
				w.WalkTo(id, "n15", "waiting_gate")
				v := w.View(id)
				if res, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "not this way"}); err != nil || !res.Applied {
					t.Fatalf("send back: %+v %v", res, err)
				}
				w.Settle()
				host.Moved = "merged-2"
				full(t, review(t, w, id))
			case "a check's send-back": // the verdict QA and every other check sends a card back with
				id := sentBackFromPublish(t, w, host)
				host.Moved = "merged-1"
				if got := review(t, w, id); !strings.Contains(got, lookAtMerge) {
					t.Fatalf("the first look is the merge:\n%s", got)
				}
				at := w.View(id).Node
				w.Finish(id, fakes.Exit{Result: PassResult("send_back")})
				w.Settle()
				if v := w.View(id); v.Node == at {
					t.Fatalf("the check did not send the card back: %+v", v)
				}
				host.Moved = "merged-2"
				full(t, review(t, w, id))
			case "not only a merge":
				id := sentBackFromPublish(t, w, host)
				host.Moved, host.NotOnlyMerge = "merged-1", true
				full(t, review(t, w, id))
			case "no commit follows":
				id := sentBackFromPublish(t, w, host)
				full(t, review(t, w, id))
			}
		})
	}
}
