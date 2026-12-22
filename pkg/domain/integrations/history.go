package integrations

import (
	"encoding/json"
	"slices"

	"agent_orchestrator/pkg/contract"
)

// HistoryKinds is ao.history's closed set of kinds: the CHECK of migrations/0747_baseline.sql, held to it by pkg/store's TestHistoryKindsAreTheTableCheck.
var HistoryKinds = []string{"card", "comment", "gate", "consult", "run", "config", "infra", "secret", "auth", "restore", "backup"}

// HistoryEntry is one row of the history journal.
type HistoryEntry struct {
	ID        int64 // set when read back
	Actor     int64
	Kind      string
	Action    string // e.g. credential.declared
	Summary   string
	ProjectID *int64
	Link      string          // a page about the change; "" = none
	Before    json.RawMessage // the state before, as JSON; nil = none
	After     json.RawMessage // the state after, as JSON; nil = none
}

// Validate refuses an entry the journal would not take.
func (e HistoryEntry) Validate() error {
	switch {
	case e.Actor <= 0:
		return contract.Refuse(400, "a history row needs the actor who made the change")
	case !slices.Contains(HistoryKinds, e.Kind):
		return contract.Refuse(400, "history kind %q is not one of %v", e.Kind, HistoryKinds)
	case e.Action == "" || e.Summary == "":
		return contract.Refuse(400, "a history row needs an action and a summary")
	case e.Before != nil && !json.Valid(e.Before), e.After != nil && !json.Valid(e.After):
		return contract.Refuse(400, "a history row's before and after must be JSON")
	}
	return nil
}
