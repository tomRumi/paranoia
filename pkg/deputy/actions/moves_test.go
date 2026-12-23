package actions_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy/actions"
)

// The card moves have no switch (the workflow's Who may move what decides, in the engine): they run with every switch off, each with a reason, one ping each, and never on a card of the
// system project or on one whose project cannot be told.
func TestTheMovesHaveNoSwitchNeedAReasonAndSpareTheSystemProject(t *testing.T) {
	r := &rec{}
	g, pings, _ := gateway(r)
	moves := map[string]string{}
	for _, a := range g.Actions {
		if a.Class == actions.ClassMoves {
			moves[a.Name] = a.Calls
		}
	}
	if len(moves) != 4 {
		t.Fatalf("the move actions are %v, want move, block, unblock and re-run", moves)
	}
	for name, calls := range moves {
		r.calls, *pings = nil, nil
		if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(sample[name])); err != nil || !slices.Contains(r.calls, calls) || len(*pings) != 1 {
			t.Errorf("%s: %v calls %v pings %v", name, err, r.calls, *pings)
		}
		for why, in := range map[string]string{
			"no reason":          strings.Replace(sample[name], `"reason":"r"`, `"reason":" "`, 1),
			"the system project": strings.Replace(sample[name], "SHOP-1", "PARA-1", 1),
			"no such card":       strings.Replace(sample[name], "SHOP-1", "SHOP-77", 1),
		} {
			r.calls, *pings = nil, nil
			if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(in)); err == nil || slices.Contains(r.calls, calls) || len(*pings) != 0 {
				t.Errorf("%s with %s: %v calls %v pings %v", name, why, err, r.calls, *pings)
			}
		}
		r.calls, r.failOn = nil, map[string]error{"moves.CardProject": errors.New("the database is down")}
		if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(sample[name])); err == nil || slices.Contains(r.calls, calls) {
			t.Errorf("%s on a card of unknown project: %v calls %v", name, err, r.calls)
		}
		r.failOn = nil
	}
	list, err := g.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range list {
		if l.Class == actions.ClassMoves && (!l.On || strings.Contains(l.Switch, "deputy_may_")) {
			t.Errorf("%s is listed as %q on=%v", l.Action, l.Switch, l.On)
		}
		// no action grades a criterion
		if l.Class == "cards" && (strings.Contains(l.Action, "grade") || strings.Contains(l.Action, "check")) {
			t.Errorf("%s: the deputy-owner grades nothing", l.Action)
		}
	}
}
