package broker

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// The owner's pages leave out the client's own probe (server/discover at a run's start: real run 4, 7 "refusals" on every run) by contract.ProbeSQL. A method the gateway does not serve is
// refused and logged with contract.MethodNotServed; this asks the real gateway for one (resources/list) and reads the row the pages' filter looks at.
func TestAnUnservedMethodIsLoggedWithTheTextThePagesKnow(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Actions: map[string]bool{"attach_evidence": true}}})
	w.serve()
	cs := w.session("factory")
	if _, err := cs.ListResources(context.Background(), nil); err == nil {
		t.Fatal("a method the gateway does not serve was answered")
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE status='refused' AND tool='resources/list' AND refusal='` + contract.MethodNotServed + `')`); n != "1" {
		t.Errorf("the refusal of an unserved method is not logged with contract.MethodNotServed: %s rows", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE ` + contract.ProbeSQL + ` AND tool='resources/list')`); n != "0" {
		t.Errorf("an unserved method other than %s counts as a probe", contract.ProbeMethod)
	}
}
