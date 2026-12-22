package broker

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// M7.5 (T-UXIDEA, design 4.3 "UX ideas"): an idea a checker has while it checks becomes its own card, linked to the card under test, and never changes the verdict. ux_ideas[] of a typed
// result are filed by the broker in the same step that records the result: a result that is refused files nothing, an accepted one files each idea once (a result submitted again does not
// file it twice). Each idea card is in the Backlog, idle, linked from the card under test, created by the run's agent, with a history row on both cards. Where the card under test goes is
// the engine's (it reads the verdict only): ci/engine/gate TestAUxIdeaDoesNotChangeWhereTheCardUnderTestGoes.
func TestAUxIdeaInATestersResultBecomesALinkedBacklogCard(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.serve()
	cs := w.session("factory")
	submit := func(args map[string]any) (string, bool) {
		t.Helper()
		res, err := callTool(t, cs, "submit_result", args)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	ideaCards := func() string {
		return w.q(`(SELECT count(*) FROM ao.cards WHERE linked_from_card_id=(SELECT card_id FROM ao.runs WHERE id=$1))`, w.runID)
	}
	idea := map[string]any{"title": "Let the search field keep its text after Back", "body_md": "Seen while testing the search page."}

	// a pass with no idea files no card
	productRecordsTheChange(w, "diff --git a/x b/x\n--- a/x\n+++ b/x\n+one line")
	productRecordsACommand(w)
	if out, isErr := submit(map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1}); isErr {
		t.Fatalf("a plain pass was refused: %s", out)
	}
	if n := ideaCards(); n != "0" {
		t.Fatalf("a pass with no idea created %s cards", n)
	}
	// a result the broker refuses files nothing, even when it carries an idea
	w.pool.Exec(ctxB, `UPDATE ao.runs SET result=NULL WHERE id=$1`, w.runID)
	if out, isErr := submit(map[string]any{"verdict": "pass", "summary": "fine", "ux_ideas": []any{idea}}); !isErr || !strings.Contains(out, "ruled_out") {
		t.Fatalf("a pass without ruled_out must be refused: %v %q", isErr, out)
	}
	if n := ideaCards(); n != "0" {
		t.Fatalf("a refused result filed %s idea cards", n)
	}
	// a pass with one idea: the result is the pass, and one linked card is in the Backlog
	if out, isErr := submit(map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1, "ux_ideas": []any{idea}}); isErr {
		t.Fatalf("a pass with one idea was refused: %s", out)
	} else if !strings.Contains(out, "Backlog") {
		t.Errorf("the answer tells the agent where its idea went: %q", out)
	}
	if v := w.q(`(SELECT result->>'verdict' FROM ao.runs WHERE id=$1)`, w.runID); v != "pass" {
		t.Fatalf("the idea changed the recorded verdict: %q", v)
	}
	got := w.q(`(SELECT string_agg(c.title||'|'||c.body_md||'|'||c.stage_key||'|'||c.state||'|'||c.wip_held::text||'|'||(c.created_by=r.agent_id)::text||'|'||(c.origin_key IS NOT NULL)::text||'|'||(c.parent_card_id IS NULL)::text||'|'||(c.project_id=r.project_id)::text, ' ; ')
		FROM ao.cards c JOIN ao.runs r ON c.linked_from_card_id=r.card_id WHERE r.id=$1)`, w.runID)
	if want := "Let the search field keep its text after Back|Seen while testing the search page.|backlog|idle|false|true|true|true|true"; got != want {
		t.Fatalf("the idea card:\n got %q\nwant %q (title|body|Backlog|idle|no WIP|by the tester|from a run|not a subtask|same project)", got, want)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.runs r ON r.id=$1 WHERE h.card_id=r.card_id AND h.actor_id=r.agent_id AND h.action='tool.ux_idea' AND h.summary LIKE '%keep its text%')`, w.runID); n != "1" {
		t.Errorf("the card under test has %s history rows for the idea, want 1", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id JOIN ao.runs r ON r.id=$1 WHERE c.linked_from_card_id=r.card_id AND h.actor_id=r.agent_id AND h.action='card.created')`, w.runID); n != "1" {
		t.Errorf("the idea card has %s 'card.created' history rows, want 1", n)
	}
	// the same result submitted again (an agent that repeats itself) does not file the idea twice
	if out, isErr := submit(map[string]any{"verdict": "pass", "summary": "fine again", "ruled_out": []string{"x"}, "criteria": okA1, "ux_ideas": []any{idea}}); isErr {
		t.Fatalf("the result submitted again was refused: %s", out)
	}
	if n := ideaCards(); n != "1" {
		t.Fatalf("submitting the same idea twice made %s cards", n)
	}
	// an idea without a title is refused, so nothing half-filed is left
	if out, isErr := submit(map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1, "ux_ideas": []any{map[string]any{"title": " "}}}); !isErr || !strings.Contains(out, "title") {
		t.Fatalf("an idea without a title must be refused in words: %v %q", isErr, out)
	}
}

// An idea in a failing QA does not hide the bug: the bug is the result, the idea is filed beside it.
func TestAUxIdeaBesideABugIsFiledAndTheBugStaysTheResult(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the form sends")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.serve()
	cs := w.session("factory")
	bug := map[string]any{"verdict": "bug", "summary": "the form does not send", "ruled_out": []string{"the page loads"}, "criteria": []any{map[string]any{"id": "A1", "grade": "fail", "evidence": "POST answered 500"}}}
	bug["ux_ideas"] = []any{map[string]any{"title": "Show the field's limit before it is reached"}}
	if res, err := callTool(t, cs, "submit_result", bug); err != nil || res.IsError {
		t.Fatalf("a bug with an idea was refused: %v %v", err, res)
	}
	if v := w.q(`(SELECT result->>'verdict' FROM ao.runs WHERE id=$1)`, w.runID); v != "bug" {
		t.Fatalf("the bug must stay the result: %q", v)
	}
	if got := w.q(`(SELECT string_agg(c.title||'|'||c.stage_key, ',') FROM ao.cards c JOIN ao.runs r ON c.linked_from_card_id=r.card_id WHERE r.id=$1)`, w.runID); got != "Show the field's limit before it is reached|backlog" {
		t.Fatalf("the idea beside a bug: %q", got)
	}
}

// The grader of M7.5: the tester's seeded role text tells it to file an idea through the field the tool really has. With `ux_ideas` taken out of seed/agents/tester/instructions.md (or the
// field renamed in the tool) this test fails: an instruction naming a field the tool does not take would be followed into a refusal or lost.
func TestTheTesterIsToldToFileUxIdeasThroughTheToolsField(t *testing.T) {
	text, err := os.ReadFile("../../seed/agents/tester/instructions.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), "ux_ideas") {
		t.Fatal("the tester's seeded role text does not tell it to file an idea as ux_ideas: an idea the tester has would be lost or mixed into the card under test")
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal([]byte(factoryTools["submit_result"].schema), &schema); err != nil {
		t.Fatal(err)
	}
	if _, ok := schema.Properties["ux_ideas"]; !ok {
		t.Fatal("submit_result takes no ux_ideas: the tester's role text names a field the tool does not have")
	}
	if !strings.Contains(factoryTools["submit_result"].desc, "ux_ideas") {
		t.Error("the tool's own description does not say what ux_ideas is for")
	}
}

// The cards a run files, whatever made them (create_card, or the ux_ideas of a result), have no per-run cap (fn-must M3). submit_result may be sent again while the run is live: an idea
// already filed is not filed twice when the same result comes again (its origin key).
func TestTheCardsARunFilesAreNotCappedAndAnIdeaIsFiledOnce(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the form sends")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.serve()
	cs := w.session("factory")
	call := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := callTool(t, cs, tool, args)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	bug := func(titles ...string) map[string]any {
		ideas := []any{}
		for _, s := range titles {
			ideas = append(ideas, map[string]any{"title": s})
		}
		return map[string]any{"verdict": "bug", "summary": "the form does not send", "ruled_out": []string{"the page loads"}, "criteria": []any{map[string]any{"id": "A1", "grade": "fail", "evidence": "POST answered 500"}}, "ux_ideas": ideas}
	}
	cards := func() string {
		return w.q(`(SELECT count(*) FROM ao.cards WHERE linked_from_card_id=(SELECT card_id FROM ao.runs WHERE id=$1))`, w.runID)
	}
	for _, r := range [][]string{{"idea one", "idea two"}, {"idea three", "idea four"}} {
		if out, isErr := call("submit_result", bug(r...)); isErr {
			t.Fatalf("a result with two ideas was refused: %s", out)
		}
	}
	for _, title := range []string{"follow-up", "another follow-up"} {
		if out, isErr := call("create_card", map[string]any{"title": title}); isErr {
			t.Fatalf("create_card was refused: %s", out)
		}
	}
	if out, isErr := call("submit_result", bug("idea one", "idea two")); isErr {
		t.Fatalf("the same result again (its ideas are cards already) was refused: %s", out)
	}
	if n := cards(); n != "6" {
		t.Fatalf("the run made %s cards, want 6 (four ideas, two cards, nothing twice)", n)
	}
}
