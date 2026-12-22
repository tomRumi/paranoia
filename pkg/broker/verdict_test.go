package broker

import (
	"strings"
	"testing"
)

// The graph's next condition routes on exact words; a result with any other word would only Block the card there ("No route"). The broker refuses it at submit, naming the allowed words, so
// the agent can submit again inside the same run. A step that no verdict condition follows takes any word; could_not_finish is always taken (the engine ends the run on it).
func TestAVerdictTheNextConditionWouldNotRouteIsRefusedAtSubmit(t *testing.T) {
	live := []string{"pass", "fail"}
	err := checkVerdictWord(live, "bug")
	if err == nil {
		t.Fatal("bug at a step whose condition routes pass and fail was accepted: the card would Block with No route")
	}
	for _, want := range []string{`"bug"`, "pass or fail", "could_not_finish", "Submit again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must name %q: %v", want, err)
		}
	}
	for _, ok := range []string{"pass", "fail", "could_not_finish"} {
		if err := checkVerdictWord(live, ok); err != nil {
			t.Errorf("%s was refused: %v", ok, err)
		}
	}
	if err := checkVerdictWord(nil, "done"); err != nil {
		t.Errorf("a step with no verdict condition takes the role's own words: %v", err)
	}
	if err := checkVerdictWord(live, ""); err == nil {
		t.Error("an empty verdict at a routed step was accepted")
	}
}

// The same rule through the real submit_result tool of a tester run at the software workflow's Live check (n20). Before the fix `bug` was recorded here and the card Blocked at the next
// condition ("No route at Live result"); now it is refused with the graph's words, the same run submits `fail`, and that is the word the condition routes to the restore Decision.
// (DB test: runs on the box.)
func TestATesterAtTheLiveCheckIsHeldToTheWordsOfTheLiveResultCondition(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester'),
		workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id='n20' WHERE id=$1`, w.runID)
	setCriteria(w, "the page works")
	w.serve()
	cs := w.session("factory")
	a1 := []any{map[string]any{"id": "A1", "grade": "fail", "evidence": "I looked"}}
	res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "bug", "summary": "the page is broken", "ruled_out": []string{"menu"}, "criteria": a1})
	if err == nil && !res.IsError {
		t.Fatal("bug at the Live check was recorded: the card would Block with No route at Live result")
	}
	out := ""
	if err != nil {
		out = err.Error()
	} else {
		out = textOf(res)
	}
	if !strings.Contains(out, "pass or fail") {
		t.Errorf("the refusal must name the graph's words: %q", out)
	}
	if v := w.q(`(SELECT coalesce(result->>'verdict','') FROM ao.runs WHERE id=$1)`, w.runID); v != "" {
		t.Errorf("a refused result was recorded: %q", v)
	}
	if res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "fail", "summary": "the page is broken", "ruled_out": []string{"menu"}, "criteria": a1}); err != nil || res.IsError {
		t.Fatalf("fail, a word of the condition, was refused: %v %v", err, res)
	}
	if v := w.q(`(SELECT result->>'verdict' FROM ao.runs WHERE id=$1)`, w.runID); v != "fail" {
		t.Errorf("the recorded verdict: %q", v)
	}
}
