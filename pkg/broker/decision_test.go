package broker

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func part(d map[string]any, i int) map[string]any { return d["options"].([]map[string]any)[i] }

// Every missing part is refused by name, for a result that reaches an owner gate and for a question with options.
func TestAResultAtAnOwnerGateNeedsTheWholeDecision(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("factory")
	submit := func(verdict string, d any) (bool, string) {
		res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": verdict, "summary": "s", "decision": d})
		if err != nil {
			t.Fatal(err)
		}
		return res.IsError, textOf(res)
	}
	refused := func(what string, d any, naming string) {
		t.Helper()
		if isErr, said := submit("pass", d); !isErr || !strings.Contains(said, naming) {
			t.Errorf("%s: want a refusal naming %q, got error=%v %q", what, naming, isErr, said)
		}
		if got := w.q(`(SELECT coalesce(result->>'verdict','') FROM ao.runs WHERE id=$1)`, w.runID); got != "" {
			t.Fatalf("%s: a refused result was recorded: %q", what, got)
		}
	}
	refused("no decision", map[string]any{}, "Missing: what, why, options")
	for _, k := range []string{"what", "why", "recommended", "reason"} {
		d := wholeDecision(2)
		delete(d, k)
		refused(k, d, "Missing: "+k)
	}
	for _, k := range []string{"label", "consequence", "pros", "cons", "cost_risk", "undo", "leads_to"} {
		d := wholeDecision(3)
		delete(part(d, 1), k)
		refused(k, d, "option 2: "+k)
	}
	for _, n := range []int{1, 5} {
		refused(fmt.Sprintf("%d options", n), wholeDecision(n), fmt.Sprintf("you gave %d", n))
	}
	none := wholeDecision(2)
	part(none, 0)["leads_to"] = "send_back"
	refused("no option goes on", none, "an option with leads_to go_on")
	other := wholeDecision(2)
	other["recommended"] = "neither"
	refused("a recommendation that is no option", other, "recommended")
	if isErr, said := submit("escalate", map[string]any{}); !isErr || !strings.Contains(said, "needs decision") {
		t.Errorf("escalate from a work step: got error=%v %q", isErr, said)
	}
	for _, n := range []int{2, 4} {
		if isErr, said := submit("pass", wholeDecision(n)); isErr {
			t.Errorf("a whole decision with %d options was refused: %q", n, said)
		}
	}
	res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "could_not_finish", "cause": "agent", "needs": "help", "summary": "s", "decision": map[string]any{}})
	if err != nil || res.IsError {
		t.Errorf("could_not_finish was asked for a decision: %v %q", err, textOf(res))
	}
	// the tester's bug goes back to Build and reaches no gate
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.runs SET node_id='n13', workflow_version_id=(SELECT id FROM ao.workflow_versions WHERE graph @> '{"edges":[{"from":"n14","to":"n15","kind":"pass"}]}' LIMIT 1) WHERE id=$1`, w.runID); err != nil {
		t.Fatal(err)
	}
	if isErr, said := submit("bug", map[string]any{}); isErr {
		t.Errorf("a tester's bug was refused: %q", said)
	}
	if isErr, said := submit("pass", map[string]any{}); !isErr || !strings.Contains(said, "needs decision") {
		t.Errorf("a tester's pass goes to the publish gate: got error=%v %q", isErr, said)
	}
}

func TestAQuestionWithOptionsNeedsTheWholeForm(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("factory")
	for _, tool := range []string{"ask_owner", "file_decision"} {
		title := map[string]string{"ask_owner": "question", "file_decision": "title"}[tool]
		for _, k := range []string{"why", "recommended", "reason"} {
			d := wholeDecision(2)
			delete(d, k)
			delete(d, "what")
			d[title] = "Which way?"
			res, err := callTool(t, cs, tool, d)
			if err != nil || !res.IsError || !strings.Contains(textOf(res), "Missing: "+k) {
				t.Errorf("%s without %s: %v %q", tool, k, err, textOf(res))
			}
		}
		for _, n := range []int{1, 5} {
			d := wholeDecision(n)
			delete(d, "what")
			d[title] = "Which way?"
			if res, err := callTool(t, cs, tool, d); err != nil || !res.IsError {
				t.Errorf("%s with %d options was taken: %v %q", tool, n, err, textOf(res))
			}
		}
		res, err := callTool(t, cs, tool, map[string]any{title: "Which way?", "why": "w", "options": []string{"yes", "no"}})
		if err != nil || !res.IsError || !strings.Contains(textOf(res), "cost_risk") {
			t.Errorf("%s with plain words: the refusal must say the form: %v %q", tool, err, textOf(res))
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1)`, w.runID); n != "0" {
		t.Errorf("a refused question reached the Inbox: %s", n)
	}
}
