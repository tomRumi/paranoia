package broker

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// M5.2: the typed result is checked by the broker at once, while the agent can still fix it (design 19 verdicts 8, 10, 11, 12): a checker (reviewer, tester) grades every acceptance line of the
// card's scope on its own and says what it ruled out; a pass cannot carry a failed line; embedded instructions seen open an Inbox notice. Another role, or a result that could not finish,
// owes none of that. A scope with no A lines refuses a checker's result (every card has criteria).
func TestTheTypedResultOfACheckerNeedsItsLines(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the title shows (read the page)", "the link works (fetch it)")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='reviewer') WHERE id=$1`, w.runID)
	w.serve() // the grant is built from the run row: the run is the reviewer's before it is served
	cs := w.session("factory")
	submit := func(args map[string]any) (string, bool) {
		res, err := callTool(t, cs, "submit_result", args)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	line := func(l, g string) map[string]any { return map[string]any{"id": l, "grade": g, "evidence": "I looked"} }
	refused := func(name, wantWords string, args map[string]any) {
		t.Helper()
		out, isErr := submit(args)
		if !isErr || !strings.Contains(out, wantWords) {
			t.Errorf("%s: want a refusal naming %q, got error=%v %q", name, wantWords, isErr, out)
		}
		if v := w.q(`(SELECT coalesce(result->>'verdict','') FROM ao.runs WHERE id=$1)`, w.runID); v != "" {
			t.Errorf("%s: a refused result was recorded (%q)", name, v)
		}
	}
	refused("no criteria", "A1", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}})
	refused("an id that is no row", "A9", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}, "criteria": []any{line("A1", "pass"), line("A2", "pass"), line("A9", "pass")}})
	refused("one of two lines", "A2", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}, "criteria": []any{line("A1", "pass")}})
	refused("no ruled_out", "ruled_out", map[string]any{"verdict": "pass", "summary": "ok", "criteria": []any{line("A1", "pass"), line("A2", "pass")}})
	refused("a pass with a failed line", "A2", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}, "criteria": []any{line("A1", "pass"), line("A2", "fail")}})
	// Slice 5 review F5: one line, one grade. A line graded fail and then pass used to keep the last grade, so a pass could be made by grading it twice.
	refused("a line graded twice", "criterion A1 is graded twice", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}, "criteria": []any{line("A1", "fail"), line("A1", "pass"), line("A2", "pass")}})
	refused("a line graded twice by case", "criterion A1 is graded twice", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}, "criteria": []any{line("A1", "pass"), line("a1 ", "pass"), line("A2", "pass")}})
	refused("a line without evidence", "evidence", map[string]any{"verdict": "bug", "summary": "x", "ruled_out": []string{"x"}, "criteria": []any{line("A1", "pass"), map[string]any{"id": "A2", "grade": "fail"}}})
	// a checker that could not do its work says so without having to grade lines it could not check
	// could_not_finish says why it stopped (cause) and what is needed (needs); the refusal names the one that is missing
	refused("could_not_finish with neither", "cause", map[string]any{"verdict": "could_not_finish", "summary": "x"})
	refused("could_not_finish with neither", "needs", map[string]any{"verdict": "could_not_finish", "summary": "x"})
	refused("could_not_finish without needs", "needs", map[string]any{"verdict": "could_not_finish", "summary": "x", "cause": "infra"})
	refused("could_not_finish without cause", "cause", map[string]any{"verdict": "could_not_finish", "summary": "x", "needs": "a browser"})
	if out, isErr := submit(map[string]any{"verdict": "could_not_finish", "summary": "the page did not load", "cause": "infra", "needs": "a browser, to read the page"}); isErr {
		t.Fatalf("an honest could_not_finish was refused for missing lines: %s", out)
	}
	w.pool.Exec(ctxB, `UPDATE ao.runs SET result=NULL WHERE id=$1`, w.runID)
	if out, isErr := submit(map[string]any{"verdict": "bug", "summary": "link broken", "ruled_out": []string{"title"}, "criteria": []any{line("A1", "pass"), line("A2", "fail")}, "embedded_instructions_seen": true}); isErr {
		t.Fatalf("a complete result with a failed line and a bug verdict was refused: %s", out)
	}
	if got := w.q(`(SELECT result->'criteria'->1->>'grade' || '/' || (result->'ruled_out'->>0) FROM ao.runs WHERE id=$1)`, w.runID); got != "fail/title" {
		t.Errorf("the graded lines and ruled_out belong in the stored result: %q", got)
	}
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1 AND kind='notice' AND card_id IS NOT NULL AND title ILIKE '%instruction%')`, w.runID); n != "1" {
		t.Errorf("embedded_instructions_seen must open one Inbox notice, got %s", n)
	}
	// the grades are the rows' grades, keyed by id, with the run that set them; the latest grade wins
	rows := `(SELECT string_agg(id||':'||passed::text||':'||set_by, ',' ORDER BY id) FROM ao.card_criteria WHERE card=(SELECT id FROM ao.cards WHERE title='dbtest card 900'))`
	if got, want := w.q(rows), fmt.Sprintf("A1:true:R-%d,A2:false:R-%d", w.runID, w.runID); got != want {
		t.Errorf("grades by row id: got %q want %q", got, want)
	}
	w.pool.Exec(ctxB, `UPDATE ao.runs SET result=NULL WHERE id=$1`, w.runID)
	if out, isErr := submit(map[string]any{"verdict": "bug", "summary": "link still broken", "ruled_out": []string{"title"}, "criteria": []any{line("A1", "fail"), line("A2", "pass")}}); isErr {
		t.Fatalf("a second result was refused: %s", out)
	}
	if got, want := w.q(rows), fmt.Sprintf("A1:false:R-%d,A2:true:R-%d", w.runID, w.runID); got != want {
		t.Errorf("the latest grade wins: got %q want %q", got, want)
	}
}

// Every card has acceptance criteria: a checker's result on a card with none is refused in words, whatever else it says.
func TestACheckersResultOnACardWithoutCriteriaIsRefused(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w)
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='reviewer') WHERE id=$1`, w.runID)
	w.serve()
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}})
	out := ""
	if err != nil {
		out = err.Error()
	} else if res.IsError {
		out = textOf(res)
	}
	if !strings.Contains(out, "this card has no acceptance criteria to grade") || !strings.Contains(out, "could_not_finish") {
		t.Fatalf("a pass on a card with no criteria must be refused in words, got %q", out)
	}
}

func TestOtherRolesAndSmallFixesOweNoLines(t *testing.T) {
	// an engineer's result needs only its verdict
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("factory")
	setCriteria(w, "something")
	if res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "done", "summary": "built"}); err != nil || res.IsError {
		t.Fatalf("an engineer's plain result was refused: %v %v", err, res)
	}
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1 AND kind='notice')`, w.runID); n != "0" {
		t.Errorf("no embedded instructions were reported, yet %s notices exist", n)
	}
	// a tester says what it ruled out and grades the one line
	w2 := newWorld(t, opts{mode: "ro"})
	setCriteria(w2, "the page works")
	w2.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w2.runID)
	w2.serve()
	cs2 := w2.session("factory")
	if res, err := callTool(t, cs2, "submit_result", map[string]any{"verdict": "pass", "summary": "fine"}); err == nil && !res.IsError {
		t.Error("a tester may not submit without ruled_out")
	}
	productRecordsTheChange(w2, "diff --git a/x b/x\n+x")
	productRecordsACommand(w2) // the seeded project declares the kind files: a pass shows the changed files and what was run
	if res, err := callTool(t, cs2, "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"overflow at 375 px"}, "criteria": okA1}); err != nil || res.IsError {
		t.Errorf("a tester on a small fix owes ruled_out only: %v %v", err, res)
	}
}

var ctxB = context.Background()

// setCriteria gives the test card these acceptance criteria, A1, A2 ... in order, none tested.
func setCriteria(w *world, texts ...string) {
	w.pool.Exec(ctxB, `DELETE FROM ao.card_criteria WHERE card=(SELECT id FROM ao.cards WHERE title='dbtest card 900')`)
	for i, text := range texts {
		w.pool.Exec(ctxB, `INSERT INTO ao.card_criteria(card,id,ordinal,text) SELECT id,$1,$2,$3 FROM ao.cards WHERE title='dbtest card 900'`, fmt.Sprintf("A%d", i+1), i+1, text)
	}
	w.pool.Exec(ctxB, `UPDATE ao.cards SET criteria_seq=$1 WHERE title='dbtest card 900'`, len(texts))
}

// okA1 grades the one acceptance criterion (A1) the test gave a checker.
var okA1 = []any{map[string]any{"id": "A1", "grade": "pass", "evidence": "I looked"}}

// T-WIP, the architect's side: create_card with subtask makes a card whose parent is the run's card, in the order the agent made them; without it the card is only linked.
func TestASubtaskIsACardWithAParentInTheOrderItWasMade(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.serve()
	cs := w.session("factory")
	for _, a := range []map[string]any{{"title": "step one", "subtask": true}, {"title": "step two", "subtask": true}, {"title": "an idea"}} {
		if res, err := callTool(t, cs, "create_card", a); err != nil || res.IsError {
			t.Fatalf("create_card %v: %v %v", a, err, res)
		}
	}
	got := w.q(`(SELECT string_agg(title||':'||coalesce(child_position::text,'-')||':'||(parent_card_id=(SELECT card_id FROM ao.runs WHERE id=$1))::text, ' | ' ORDER BY no) FROM ao.cards WHERE title IN ('step one','step two'))`, w.runID)
	if got != "step one:1:true | step two:2:true" {
		t.Errorf("subtasks: %q", got)
	}
	if got := w.q(`(SELECT coalesce(parent_card_id::text,'none')||'/'||coalesce(linked_from_card_id::text,'none') FROM ao.cards WHERE title='an idea')`); !strings.HasSuffix(got, "none") && !strings.HasPrefix(got, "none/") {
		t.Errorf("an idea is linked to the card, it is not its subtask: %q", got)
	}
}

// A subtask is scoped by the run that makes it (no architect scopes it later, it is placed after the Refinement gate): create_card takes its scope_md, with the same limit as write_scope, and a
// checker's pass on that subtask grades the lines it was given.
func TestASubtaskMadeWithAScopeHasItsCriteriaAndACheckerCanGradeThem(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.serve()
	cs := w.session("factory")
	scope := "Scope."
	if res, err := callTool(t, cs, "create_card", map[string]any{"title": "scoped step", "subtask": true, "scope_md": scope, "criteria": []string{"the title shows (read the page)", "the link works (fetch it)"}}); err != nil || res.IsError {
		t.Fatalf("create_card with scope_md: %v %v", err, res)
	}
	if got := w.q(`(SELECT scope_md FROM ao.cards WHERE title='scoped step')`); got != scope {
		t.Fatalf("the subtask has no scope: %q", got)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE c.title='scoped step' AND h.action='card.scope_edited')`); n != "1" {
		t.Errorf("the scope write leaves one history row on the subtask, got %s", n)
	}
	if got := w.q(`(SELECT string_agg(k.id||'='||k.text, '; ' ORDER BY k.ordinal) FROM ao.card_criteria k JOIN ao.cards c ON c.id=k.card WHERE c.title='scoped step')`); got != "A1=the title shows (read the page); A2=the link works (fetch it)" {
		t.Errorf("the subtask has its criteria as rows, in order: %q", got)
	}
	if res, err := callTool(t, cs, "create_card", map[string]any{"title": "too long", "subtask": true, "scope_md": strings.Repeat("x\n", 12000)}); err == nil && !res.IsError {
		t.Error("a scope_md over the write_scope limit was accepted")
	}
	// the checker of that subtask: its run is on the new card
	w.pool.Exec(ctxB, `UPDATE ao.runs SET card_id=(SELECT id FROM ao.cards WHERE title='scoped step'), agent_id=(SELECT id FROM ao.agents WHERE name='reviewer'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='reviewer') WHERE id=$1`, w.runID)
	w.restart()
	line := func(l string) map[string]any {
		return map[string]any{"id": l, "grade": "pass", "evidence": "I looked"}
	}
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}, "criteria": []any{line("A1"), line("A2")}})
	if err != nil || res.IsError {
		t.Fatalf("a checker could not pass a subtask with its criteria graded: %v %v", err, textOf(res))
	}
}

// Soak finding (slice 5, H-ask): a question for a run whose card has already left it (cancelled, moved, blocked) must not be recorded. The database rule that closes a card's open question fires when
// the CARD changes, so a question that lands after that change is never closed: the Inbox would show a question nobody can answer. The row is written only while the card is running that run
// (starting or running), with the card's row held so the card cannot leave in between.
func TestAQuestionForACardThatLeftTheRunIsNotRecorded(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.serve()
	cs := w.session("factory")
	w.pool.Exec(ctxB, `UPDATE ao.cards SET state='idle', engine_node=NULL WHERE title='dbtest card 900'`) // the owner cancelled the card; the run's container has not gone yet
	res, err := callTool(t, cs, "ask_owner", map[string]any{"question": "May I go on?", "why": "I need to know."})
	if err == nil && !res.IsError {
		t.Fatalf("a question for a card that is no longer running the run was accepted: %v", textOf(res))
	}
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1 AND kind='question')`, w.runID); n != "0" {
		t.Fatalf("%s question rows were left for a card that is not waiting for them", n)
	}
	w.pool.Exec(ctxB, `UPDATE ao.cards SET state='running', engine_node='n3' WHERE title='dbtest card 900'`)
	if res, err := callTool(t, cs, "ask_owner", map[string]any{"question": "May I go on?", "why": "I need to know."}); err != nil || res.IsError {
		t.Fatalf("a question while the card runs the run is recorded: %v %v", err, res)
	}
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1 AND kind='question' AND status='open')`, w.runID); n != "1" {
		t.Fatalf("want one open question, got %s", n)
	}
}

// M6.2: an agent in rw cannot publish or restore: those are the engine's connector node and the owner's button, and the factory server offers no tool for them (design 4.6:
// "run by the engine, not by an agent"). A tool added later that names a connector verb fails this test and needs the owner's decision.
func TestNoFactoryToolPublishesOrRestores(t *testing.T) {
	for name := range factoryTools {
		for _, verb := range []string{"publish", "restore", "effect_check", "connector"} {
			if strings.Contains(name, verb) {
				t.Errorf("factory tool %q names the connector verb %q: agents do not publish or restore", name, verb)
			}
		}
	}
	if len(factoryTools) == 0 {
		t.Fatal("no factory tools")
	}
}

// Every write to the scope keeps the previous text: the architect's write_scope adds a history row, attributed to the run's agent, whose "before" is the text it replaced. An unchanged write adds none.
func TestWriteScopeKeepsThePreviousTextInTheHistory(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.pool.Exec(ctxB, `UPDATE ao.cards SET scope_md='A1: the old line' WHERE title='dbtest card 900'`) // the scope text the write replaces (criteria are rows now, not lines of it)
	w.serve()
	cs := w.session("factory")
	rows := func() string {
		return w.q(`(SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE c.title='dbtest card 900' AND h.action='card.scope_edited')`)
	}
	if _, err := callTool(t, cs, "write_scope", map[string]any{"scope_md": "A1: the new line"}); err != nil {
		t.Fatal(err)
	}
	if n := rows(); n != "1" {
		t.Fatalf("a changed scope adds one history row, got %s", n)
	}
	if got := w.q(`(SELECT (h.before->>'scope_md') || '|' || (h.after->>'scope_md') || '|' || (h.actor_id=$1)::text || '|' || (h.run_id=$2)::text FROM ao.history h WHERE h.action='card.scope_edited')`, w.agentID(), w.runID); got != "A1: the old line|A1: the new line|true|true" {
		t.Errorf("the row must keep the previous text, name the agent and the run: %q", got)
	}
	if _, err := callTool(t, cs, "write_scope", map[string]any{"scope_md": "A1: the new line"}); err != nil {
		t.Fatal(err)
	}
	if n := rows(); n != "1" {
		t.Errorf("a write that leaves the scope as it was adds no row, got %s", n)
	}
}

// R5-3 (run 5): a tester's submit_result was refused five times and the run page said only "error", so nobody could say why. The words the agent is given are on the call's row, and the run page shows them.
func TestARefusedResultKeepsItsReasonOnTheCallsRow(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the title shows")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.serve()
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "ok", "criteria": okA1}) // no ruled_out
	if err != nil || !res.IsError {
		t.Fatalf("the result should be refused: %v %v", err, res)
	}
	told := textOf(res)
	if got := w.q(`(SELECT coalesce(refusal,'') FROM ao.tool_calls WHERE run_id=$1 AND tool='submit_result' ORDER BY id DESC LIMIT 1)`, w.runID); got != told || got == "" {
		t.Errorf("the row must hold the words the agent was given.\n row: %q\n told: %q", got, told)
	}
}

// Class of R5-3: arguments that do not parse are told as that, not as a missing field (the tool used to answer "verdict is required" to {"verdict": 5}).
func TestArgumentsThatDoNotParseAreToldAsThat(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": 5})
	out := ""
	if err != nil {
		out = err.Error()
	} else if res.IsError {
		out = textOf(res)
	}
	if out == "" || strings.Contains(out, "verdict is required") {
		t.Fatalf("a verdict of the wrong type must be refused as such, got %q", out)
	}
}

// Real run 3 (problem 7): the reviewer graded criterion A1 "fail" at the proposal step, before the engineer had changed anything, so the owner met "Approve proposal" with a failed mark. A checker
// grades the criteria only once the product's record of the card's branch shows a change: before that its result carries a verdict and no grades (a grade is refused in words, and a result with
// none is not asked for them). Where the product has no record, or the project keeps no repository, nothing is known about a change and grading goes on as it always did.
func TestNoCriterionIsGradedBeforeAChangeExists(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the README says hello")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='reviewer'),
		run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=card_id)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=card_id)||':x', workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, w.runID)
	w.key = w.q(`(SELECT run_key FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `)`) // the engine's key of a card run: the evidence of a placement is found by it
	w.serve()
	cs := w.session("factory")
	submit := func(args map[string]any) (string, bool) {
		res, err := callTool(t, cs, "submit_result", args)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	record := func(body string) {
		w.pool.Exec(ctxB, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT card_id, id, 'branch_diff', 'Changed files', $2, (SELECT id FROM ao.actors WHERE name='system') FROM ao.runs WHERE id=$1`, w.runID, body)
	}
	graded := map[string]any{"verdict": "pass", "summary": "the proposal is right", "ruled_out": []string{"x"}, "criteria": okA1}
	bare := map[string]any{"verdict": "pass", "summary": "the proposal is right", "ruled_out": []string{"x"}}
	grades := func() string {
		return w.q(`(SELECT coalesce(string_agg(id||':'||coalesce(passed::text,'none'), ','),'') FROM ao.card_criteria WHERE card=(SELECT id FROM ao.cards WHERE title='dbtest card 900'))`)
	}
	record("The card's branch card/X-1 changes no file against main.")
	if out, isErr := submit(graded); !isErr || !strings.Contains(out, "no change") {
		t.Errorf("a grade before any change exists must be refused, in words that say why: error=%v %q", isErr, out)
	}
	if g := grades(); g != "A1:none" {
		t.Errorf("a criterion was graded before a change existed: %s", g)
	}
	if out, isErr := submit(bare); isErr {
		t.Fatalf("a checker's result before any change is not asked for grades: %s", out)
	}
	if g := grades(); g != "A1:none" {
		t.Errorf("a result with no grades left a grade: %s", g)
	}
	w.pool.Exec(ctxB, `UPDATE ao.runs SET result=NULL WHERE id=$1`, w.runID)
	record("diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -0,0 +1 @@\n+hello\n")
	if out, isErr := submit(graded); isErr {
		t.Fatalf("with a change the checker grades as before: %s", out)
	}
	if g := grades(); g != "A1:true" {
		t.Errorf("grades after a change: %s", g)
	}
}

// A tester's pass before any change exists owes no grades, but it still owes its proof: holding the grades back must not skip the proof check (a pass with no change was recorded without proof).
func TestATesterPassBeforeAnyChangeStillOwesItsProof(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the README says hello")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester'),
		run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=card_id)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=card_id)||':x', workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, w.runID)
	w.key = w.q(`(SELECT run_key FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `)`)
	w.pool.Exec(ctxB, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT card_id, id, 'branch_diff', 'Changed files', 'The card''s branch card/X-1 changes no file against main.', (SELECT id FROM ao.actors WHERE name='system') FROM ao.runs WHERE id=$1`, w.runID)
	w.serve()
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "ok", "ruled_out": []string{"x"}})
	if err == nil && !res.IsError {
		t.Fatalf("a tester's pass with no change and no proof was recorded")
	}
	out := ""
	if err != nil {
		out = err.Error()
	} else {
		out = textOf(res)
	}
	if !strings.Contains(out, "your own evidence") && !strings.Contains(out, "a pass is refused") {
		t.Errorf("the refusal must be about the missing proof: %q", out)
	}
}
