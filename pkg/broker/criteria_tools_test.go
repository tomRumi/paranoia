package broker

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// add_criterion, edit_criterion and delete_criterion are the architect's own tools on the card's criteria rows: a new row gets the next id, an edit clears the grade the old words had, a delete leaves its
// last version in the history, and an id is never given twice. Each refusal says what to do. The tools write only the run's own card.
func TestTheCriterionToolsAddEditAndDeleteRows(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Fields: map[string]string{"criteria_text": "rw"}}})
	w.serve()
	cs := w.session("factory")
	setCriteria(w)
	call := func(name string, args map[string]any) (string, bool) {
		res, err := callTool(t, cs, name, args)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	rows := func() string {
		return w.q(`(SELECT coalesce(string_agg(id||'='||text||'='||coalesce(passed::text,'-'), '; ' ORDER BY ordinal),'') FROM ao.card_criteria WHERE card=(SELECT id FROM ao.cards WHERE title='dbtest card 900'))`)
	}
	for _, text := range []string{"the title shows", "the link works"} {
		if out, isErr := call("add_criterion", map[string]any{"text": text}); isErr {
			t.Fatalf("add_criterion: %s", out)
		}
	}
	if got := rows(); got != "A1=the title shows=-; A2=the link works=-" {
		t.Fatalf("two adds: %q", got)
	}
	w.pool.Exec(ctxB, `UPDATE ao.card_criteria SET passed=true, set_by='R-1', set_at=now() WHERE id='A1'`)
	if out, isErr := call("edit_criterion", map[string]any{"id": "a1", "text": "the heading shows"}); isErr {
		t.Fatalf("edit_criterion: %s", out)
	}
	if got := rows(); got != "A1=the heading shows=-; A2=the link works=-" {
		t.Errorf("an edit clears the grade the old words had: %q", got)
	}
	if out, isErr := call("delete_criterion", map[string]any{"id": "A2"}); isErr {
		t.Fatalf("delete_criterion: %s", out)
	}
	if out, isErr := call("add_criterion", map[string]any{"text": "a new one"}); isErr {
		t.Fatalf("add_criterion after a delete: %s", out)
	}
	if got := rows(); got != "A1=the heading shows=-; A3=a new one=-" {
		t.Errorf("a deleted id is not given out again: %q", got)
	}
	for name, args := range map[string]map[string]any{"edit_criterion": {"id": "A9", "text": "x"}, "delete_criterion": {"id": "A9"}} {
		if out, isErr := call(name, args); !isErr || !strings.Contains(out, "A9") || !strings.Contains(out, "A1, A3") {
			t.Errorf("%s of a missing row must say which rows there are: %v %q", name, isErr, out)
		}
	}
	if out, isErr := call("add_criterion", map[string]any{"text": "  "}); !isErr {
		t.Errorf("an empty criterion was accepted: %q", out)
	}
	// every change is a version, attributed to the agent and the run
	if n := w.q(`(SELECT count(*) FROM ao.history h WHERE h.action='card.criteria_edited' AND h.run_id=$1 AND h.actor_id=$2)`, w.runID, w.agentID()); n != "5" {
		t.Errorf("3 adds, 1 edit and 1 delete are 5 history rows of the run, got %s", n)
	}
}
