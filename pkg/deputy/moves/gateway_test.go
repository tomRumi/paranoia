package moves_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/deputy/moves"
	prsvc "agent_orchestrator/pkg/service/projects"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
)

// The deputy-owner's card actions through its gateway, as cmd/ao wires it, against the database and the engine.

type gate struct {
	r   *rig
	g   *actions.Gateway
	do  contract.ActorID
	set *stsvc.Service
}

func (r *rig) gateway() *gate {
	r.t.Helper()
	sets := &stsvc.Service{UoW: store.SettingsUnit{DB: r.pool}}
	pb := wfbind.ProjectBinder{DB: r.pool} // the policy asks the projects service whether a project is the system one
	s := actions.Services{Projects: &prsvc.Service{UoW: pb.Unit(), Connectors: pb}, Cards: &store.Cards{DB: r.pool}, Moves: moves.Cards{Engine: r.eng, Pool: r.pool}}
	var by int64
	if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.actors WHERE name='deputy-owner'`).Scan(&by); err != nil {
		r.t.Fatal(err)
	}
	return &gate{r: r, set: sets, do: contract.ActorID(by), g: &actions.Gateway{Actions: actions.Registry(s), On: sets.DeputyMay, Policy: actions.PolicyOf(s),
		Ping: func(context.Context, string, string) error { return nil }, Logf: func(string, ...any) {}}}
}

func (g *gate) act(action string, in map[string]any) error {
	raw, _ := json.Marshal(in)
	_, err := g.g.Do(contract.WithOwnerAsked(g.r.ctx), g.do, action, raw) // these tests are the owner asking; what it may do by itself is pkg/engine's
	return err
}

func (g *gate) ok(action string, in map[string]any) {
	g.r.t.Helper()
	if err := g.act(action, in); err != nil {
		g.r.t.Fatalf("%s %v: %v", action, in, err)
	}
}

func (g *gate) cardsClass(on bool) {
	g.r.t.Helper()
	if err := g.set.SetDeputyMay(g.r.ctx, contract.ActorID(g.r.user), "cards", on); err != nil {
		g.r.t.Fatal(err)
	}
}

func (r *rig) keyOf(card int64) (key string) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	return key
}

// bare is a Backlog card with no criterion.
func (r *rig) bare(project, title string) (int64, string) {
	r.t.Helper()
	id := r.card(project, title)
	r.exec(`DELETE FROM ao.card_criteria WHERE card=$1`, id)
	return id, r.keyOf(id)
}

func (r *rig) criteria(card int64) string {
	r.t.Helper()
	all, err := store.Criteria(r.ctx, r.pool, card)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, c := range all {
		out = append(out, c.ID+"="+c.Text)
	}
	return strings.Join(out, "; ")
}

func (r *rig) byDeputy(card int64, words string) int {
	r.t.Helper()
	return r.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND a.name='deputy-owner' AND h.summary LIKE '%'||$2::text||'%'`, card, words)
}

func TestTheDeputyOwnerWritesACardsCriteriaAndThenStartsIt(t *testing.T) {
	r := newRig(t)
	g := r.gateway()
	g.cardsClass(true)
	r.tick("demo", [2]string{"backlog", "build"})
	id, key := r.bare("demo", "bare")

	refusedWith(t, g.act("moves_move", map[string]any{"card": key, "stage": "build", "reason": "triaged"}), "has no acceptance criteria")
	refusedWith(t, g.act("cards_add_criteria", map[string]any{"card": key, "criteria": []string{"kept out", " "}}), "Criterion 2")
	if got := r.criteria(id); got != "" {
		t.Fatalf("a refused list wrote %q", got)
	}
	g.ok("cards_add_criteria", map[string]any{"card": key, "criteria": []string{"one", "two", "three"}})
	g.ok("cards_edit_criterion", map[string]any{"card": key, "id": "A2", "text": "two, sharper"})
	g.ok("cards_delete_criterion", map[string]any{"card": key, "id": "A3"})
	if got := r.criteria(id); got != "A1=one; A2=two, sharper" {
		t.Fatalf("criteria %q", got)
	}
	if n := r.byDeputy(id, ""); n < 5 {
		t.Errorf("%d history rows of the deputy-owner for three added, one edited, one deleted", n)
	}
	g.ok("moves_move", map[string]any{"card": key, "stage": "build", "reason": "triaged"})
	if v := r.view(id); v.Stage != "build" {
		t.Errorf("the card is not in Build: %+v", v)
	}
}

func TestTheDeputyOwnerWritesNoCriteriaOutsideTheBacklogOrWithTheClassOff(t *testing.T) {
	r := newRig(t)
	g := r.gateway()
	id := r.card("demo", "c")
	key := r.keyOf(id)
	const before = "A1=the work is done"
	writes := func(card string) map[string]map[string]any {
		return map[string]map[string]any{
			"cards_add_criteria":     {"card": card, "criteria": []string{"new"}},
			"cards_edit_criterion":   {"card": card, "id": "A1", "text": "new"},
			"cards_delete_criterion": {"card": card, "id": "A1"},
		}
	}
	refused := func(what, card, word string) {
		t.Helper()
		for action, in := range writes(card) {
			if err := g.act(action, in); err == nil || !strings.Contains(err.Error(), word) {
				t.Errorf("%s on %s: %v, want a refusal saying %q", action, what, err, word)
			}
		}
		if got := r.criteria(id); got != before {
			t.Fatalf("%s wrote: %q", what, got)
		}
	}
	refused("the class off", key, "deputy_may_cards is off")
	g.cardsClass(true)
	refused("no such card", "DEMO-999", "card")
	for _, state := range []string{"waiting_gate", "running", "blocked"} {
		r.at(id, "n2", state, "build", map[string]string{"blocked": "build"}[state])
		refused("a "+state+" card", key, "backlog")
		// the store holds it in the write's own transaction, so a card started between the policy's read and the write is left alone too
		s, by := &store.Cards{DB: r.pool}, g.do
		_, addErr := s.AddBacklogCriteria(r.ctx, key, []string{"new"}, by)
		for i, err := range []error{addErr, s.EditBacklogCriterion(r.ctx, key, "A1", "new", by), s.DeleteBacklogCriterion(r.ctx, key, "A1", by)} {
			if err == nil {
				t.Errorf("store write %d on a %s card was accepted", i, state)
			}
		}
		if got := r.criteria(id); got != before {
			t.Fatalf("the store wrote on a %s card: %q", state, got)
		}
	}
}

func TestTheGatewayMovesByTheWorkflowsTableAlone(t *testing.T) {
	r := newRig(t)
	g := r.gateway() // every switch off: none decides a move
	r.tick("demo")
	r.tick("second", [2]string{"backlog", "build"}, [2]string{"build", "blocked"}, [2]string{"blocked", "build"}, [2]string{"build", "backlog"})
	no, yes := r.card("demo", "no tick"), r.card("second", "ticked")
	refusedWith(t, g.act("moves_move", map[string]any{"card": r.keyOf(no), "stage": "build", "reason": "start it"}), "Who may move what", "/moves")
	if v := r.view(no); v.Stage != "backlog" {
		t.Errorf("a refused start moved the card: %+v", v)
	}
	key := r.keyOf(yes)
	step := func(action, reason string, more map[string]any) {
		t.Helper()
		in := map[string]any{"card": key, "reason": reason}
		for k, v := range more {
			in[k] = v
		}
		g.ok(action, in)
		if n := r.byDeputy(yes, reason); n != 1 {
			t.Errorf("%s: %d history rows of the deputy-owner say %q, want 1", action, n, reason)
		}
	}
	step("moves_move", "start it", map[string]any{"stage": "build"})
	if v := r.view(yes); v.Stage != "build" {
		t.Fatalf("not started: %+v", v)
	}
	refusedWith(t, g.act("moves_unblock", map[string]any{"card": key, "reason": "x"}), "not blocked")
	r.at(yes, "n2", "waiting_gate", "build", "")
	step("moves_block", "waits for a key", nil)
	step("moves_unblock", "the key came", nil)
	r.at(yes, "n2", "blocked", "build", "build")
	step("moves_rerun", "the proxy is up", nil)
	r.at(yes, "n2", "waiting_gate", "build", "")
	step("moves_move", "not ready", map[string]any{"stage": "backlog"})
	if v := r.view(yes); v.Stage != "backlog" {
		t.Errorf("not back: %s", fmt.Sprint(v))
	}
}
