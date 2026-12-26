package actions_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
)

type waitsFor struct{ actions.CardsAPI }

func (waitsFor) Reopen(context.Context, string, contract.ActorID, string) (string, error) {
	return "SHOP-9", nil
}

// PAR-41: the deputy-owner is told when the card it reopened now holds up a parent.
func TestReopenSaysThatAParentWaits(t *testing.T) {
	for _, a := range actions.Registry(actions.Services{Cards: waitsFor{}}) {
		if a.Name != "cards_reopen" {
			continue
		}
		done, err := a.Run(context.Background(), 1, json.RawMessage(`{"card":"SHOP-1"}`))
		if err != nil || !strings.Contains(done.Summary, "SHOP-9 is waiting for it and nothing starts it by itself: start it") {
			t.Errorf("cards_reopen: %q %v", done.Summary, err)
		}
		return
	}
	t.Fatal("no action cards_reopen")
}
