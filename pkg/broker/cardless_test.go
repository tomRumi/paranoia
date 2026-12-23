package broker

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Design fn-projenv 7, Q1 (a): the deputy's Done check runs read-only in its card's project environment and its verdict comes back as the run's typed result. That rests on the
// card-less result path: a run with no card, no project and no graph node, in mode ro, is offered submit_result, the broker records its verdict on the run's row, and the walled
// launcher reads it back from there (Opener.Result, which Walls.Inspect asks). If any link of this did not hold, the check would fall back to (c), a card run (an engine change).
func TestACardlessReadOnlyRunRecordsItsResultOnItsRow(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	if _, err := w.pool.Exec(ctxB, `UPDATE ao.runs SET kind='check', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, slot_pool='chat',
		agent_id=(SELECT id FROM ao.agents WHERE name='deputy-owner'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='deputy-owner') WHERE id=$1`, w.runID); err != nil {
		t.Fatal(err)
	}
	w.serve()
	cs := w.session("factory")
	if n := toolNames(t, cs); !slices.Contains(n, "submit_result") {
		t.Fatalf("a card-less ro run is not offered submit_result: %v", n)
	}
	res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "pass", "summary": "Opened the contact page; the new number shows.", "ruled_out": []string{"GET / 200"}})
	if err != nil || res.IsError {
		t.Fatalf("the card-less run's result was refused: %v %s", err, textOf(res))
	}
	raw, err := (&Opener{Pool: w.pool}).Result(ctxB, w.key)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Verdict, Summary string
		RuledOut         []string `json:"ruled_out"`
	}
	json.Unmarshal(raw, &got)
	if got.Verdict != "pass" || got.Summary == "" || len(got.RuledOut) != 1 {
		t.Fatalf("the run's row holds %s; want the verdict pass with its summary and ruled_out", raw)
	}
	// and nothing of it landed on a card: the run has none
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE run_id=$1 AND card_id IS NOT NULL)`, w.runID); n != "0" {
		t.Errorf("%s history rows of the card-less run name a card", n)
	}
}

// K19 (Fable 5.2 item 7): a card-less run (a chat, a deputy check) cannot ask the owner or raise a Decision through the factory: nobody could answer either in the app. Both are
// refused in words that name the run's own channel, and nothing is written: no Inbox item, no Decision.
func TestACardlessRunIsToldItsChannelForQuestionsAndDecisions(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	if _, err := w.pool.Exec(ctxB, `UPDATE ao.runs SET kind='chat', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, slot_pool='chat' WHERE id=$1`, w.runID); err != nil {
		t.Fatal(err)
	}
	w.serve()
	cs := w.session("factory")
	for tool, args := range map[string]map[string]any{
		"ask_owner":     {"question": "Which colour?", "why": "The page needs one."},
		"file_decision": {"title": "Pick a colour", "why": "two are fine", "options": []string{"red", "blue"}},
	} {
		if !slices.Contains(toolNames(t, cs), tool) {
			t.Fatalf("the agent of this world is not given %s; the test needs it", tool)
		}
		res, err := callTool(t, cs, tool, args)
		if err != nil || !res.IsError || !strings.Contains(textOf(res), "in chat, ask in your reply") && !strings.Contains(textOf(res), "In chat, ask in your reply") || !strings.Contains(textOf(res), "cannot_check") {
			t.Errorf("%s on a card-less run: %v %q, want the refusal naming the channel", tool, err, textOf(res))
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1)`, w.runID); n != "0" {
		t.Errorf("%s Inbox items from a card-less run", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.decisions WHERE run_id=$1)`, w.runID); n != "0" {
		t.Errorf("%s Decisions from a card-less run", n)
	}
}
