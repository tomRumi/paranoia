package broker

import (
	"fmt"
	"strings"
	"testing"
)

// gateStep puts the test world's run on the software workflow at `node` as `agent`, with the engine's key of a card run, and returns its submit_result.
func gateStep(t *testing.T, w *world, agent, node string) func(map[string]any) (string, bool) {
	t.Helper()
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name=$2), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name=$2), node_id=$3,
		run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=card_id)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=card_id)||':x', workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, w.runID, agent, node)
	w.key = w.q(`(SELECT run_key FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `)`)
	w.serve()
	cs := w.session("factory")
	return func(args map[string]any) (string, bool) {
		w.pool.Exec(ctxB, `UPDATE ao.runs SET result=NULL WHERE id=$1`, w.runID)
		res, err := callTool(t, cs, "submit_result", args)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
}

const aChange = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -0,0 +1 @@\n+hello\n"

var yesOrNo = map[string]any{"what": "the proposal", "why": "it needs the owner", "recommended": "go", "reason": "it is sound", "options": []any{
	map[string]any{"label": "go", "consequence": "built", "pros": "done", "cons": "none", "cost_risk": "low", "undo": "revert", "leads_to": "go_on"},
	map[string]any{"label": "back", "consequence": "redone", "pros": "safer", "cons": "slower", "cost_risk": "low", "undo": "none", "leads_to": "send_back"}}}

// A step an agent's gate reads accepts exactly approve, send_back and escalate (and could_not_finish): before, pass or done was recorded there and the gate sent the card back or blocked it.
func TestAStepAGateReadsAcceptsOnlyTheGateWords(t *testing.T) {
	for _, node := range []string{"n7", "n10"} {
		w := newWorld(t, opts{mode: "ro"})
		setCriteria(w, "the README says hello")
		submit := gateStep(t, w, "reviewer", node)
		args := func(v string) map[string]any {
			a := map[string]any{"verdict": v, "summary": "looked", "ruled_out": []string{"x"}}
			if node == "n10" { // the result check grades; the proposal does not
				a["criteria"] = okA1
			}
			return a
		}
		for _, v := range []string{"pass", "bug", "fail", "done", "ok"} {
			out, isErr := submit(args(v))
			if !isErr || !strings.Contains(out, "approve or send_back or escalate") {
				t.Errorf("%s: %q must be refused with the step's words: %v %q", node, v, isErr, out)
			}
		}
		for _, v := range []string{"approve", "send_back", "escalate"} {
			a := args(v)
			if v == "escalate" {
				a["decision"] = yesOrNo
			}
			if out, isErr := submit(a); isErr {
				t.Errorf("%s: %q is a word of the step and was refused: %q", node, v, out)
			}
		}
		if out, isErr := submit(map[string]any{"verdict": "could_not_finish", "summary": "no", "cause": "infra", "needs": "a tool"}); isErr {
			t.Errorf("%s: could_not_finish was refused: %q", node, out)
		}
	}
}

// A tester failed a criterion, the repair is proposed and the branch holds the first build: the reviewer judges the proposal with a verdict only. Grading it would overwrite the tester's fail with a
// grade on a change nobody made yet.
func TestAProposalAfterAFailedCriterionTakesNoGrades(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the README says hello")
	submit := gateStep(t, w, "reviewer", "n7")
	w.pool.Exec(ctxB, `UPDATE ao.card_criteria SET passed=false WHERE card=(SELECT card_id FROM ao.runs WHERE id=$1)`, w.runID)
	productRecordsTheChange(w, aChange)
	grade := func() string {
		return w.q(`(SELECT passed FROM ao.card_criteria WHERE card=(SELECT card_id FROM ao.runs WHERE id=$1) AND id='A1')`, w.runID)
	}
	a := map[string]any{"verdict": "approve", "summary": "the repair is right", "ruled_out": []string{"x"}, "criteria": okA1}
	out, isErr := submit(a)
	if !isErr || !strings.Contains(out, "judges a proposal") || !strings.Contains(out, "send your verdict and no criteria") {
		t.Errorf("grades on a proposal must be refused with what to send: %v %q", isErr, out)
	}
	delete(a, "criteria")
	if out, isErr := submit(a); isErr {
		t.Fatalf("a verdict without grades was refused: %q", out)
	}
	if g := grade(); g != "false" {
		t.Errorf("the tester's fail did not stay: %q", g)
	}
}

// The result check grades the change: a result there with no grade, or not for every criterion, is still refused.
func TestTheResultCheckStillOwesEveryCriterion(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the README says hello", "the page loads")
	submit := gateStep(t, w, "reviewer", "n10")
	productRecordsTheChange(w, aChange)
	a := map[string]any{"verdict": "approve", "summary": "fine", "ruled_out": []string{"x"}}
	if out, isErr := submit(a); !isErr || !strings.Contains(out, "A1") {
		t.Errorf("no grades at the result check: %v %q", isErr, out)
	}
	a["criteria"] = okA1
	if out, isErr := submit(a); !isErr || !strings.Contains(out, "A2") {
		t.Errorf("one criterion left ungraded: %v %q", isErr, out)
	}
}

// A tester whose run a gate reads says approve where elsewhere it says pass: the proof is owed all the same, and no refusal sends it to a word the step would refuse.
func TestATesterAtAGateStepOwesItsProofAndIsNeverToldBug(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the README says hello")
	submit := gateStep(t, w, "tester", "n10")
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	productRecordsTheChange(w, aChange)
	a := map[string]any{"verdict": "approve", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1}
	out, isErr := submit(a)
	if !isErr || !strings.Contains(out, "through run_check ended with exit code 0") {
		t.Errorf("an approve with no proof: %v %q", isErr, out)
	}
	for _, word := range []string{"bug", "a fail"} {
		if strings.Contains(out, word) {
			t.Errorf("the refusal names %q, which the step refuses: %q", word, out)
		}
	}
	a["criteria"] = []any{map[string]any{"id": "A1", "grade": "fail", "evidence": "I looked"}}
	if out, isErr := submit(a); !isErr || !strings.Contains(out, "send_back") || strings.Contains(out, "bug") {
		t.Errorf("a failed criterion with approve: %v %q", isErr, out)
	}
}
