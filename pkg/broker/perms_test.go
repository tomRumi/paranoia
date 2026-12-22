package broker

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// A tool the matrix does not give is refused in words naming the row and the agent, and a grade from an agent without the grades right is refused the same way. Nothing is written.
func TestTheBrokerRefusesWhatTheMatrixDoesNotGiveAndNamesTheRow(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Fields: map[string]string{"description": "ro", "criteria_text": "ro", "criteria_grades": "ro"}, Actions: map[string]bool{"create_card": true}}})
	w.serve()
	cs := w.session("factory")
	setCriteria(w, "the page works")
	if n := toolNames(t, cs); len(n) != 2 {
		t.Fatalf("submit_result and create_card only, got %v", n)
	}
	_, err := callTool(t, cs, "write_scope", map[string]any{"scope_md": "x"})
	if err == nil || !strings.Contains(err.Error(), "Description is read-only for engineer") {
		t.Errorf("a ro description: %v", err)
	}
	_, err = callTool(t, cs, "ask_owner", map[string]any{"question": "q"})
	if err == nil || !strings.Contains(err.Error(), "Ask the owner is off for engineer") {
		t.Errorf("an action that is off: %v", err)
	}
	res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "pass", "summary": "s", "criteria": okA1})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "AC pass is read-only for engineer") {
		t.Errorf("a grade without the right: %v %v", err, res)
	}
	if n := w.q(`(SELECT count(*) FROM ao.card_criteria WHERE passed IS NOT NULL)`); n != "0" {
		t.Errorf("a refused grade wrote %s grades", n)
	}
}
