package broker

import (
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// createIn calls create_card and returns its answer and whether it was an error (a refusal by the tool or by the guard).
func createIn(t *testing.T, w *world, args map[string]any) (string, bool) {
	t.Helper()
	res, err := callTool(t, w.session("factory"), "create_card", args)
	if err != nil {
		return err.Error(), true
	}
	return textOf(res), res.IsError
}

// setAnyProject switches the create_card_any_project right of every agent version and serves the run again with the new grant.
func setAnyProject(w *world, on bool) {
	w.t.Helper()
	if _, err := w.pool.Exec(ctxB, `UPDATE ao.agent_versions SET permissions=jsonb_set(permissions,'{actions,create_card_any_project}',to_jsonb($1::boolean))`, on); err != nil {
		w.t.Fatal(err)
	}
	w.restart()
}

// create_card's `project` names another project's Backlog only with the agent's create_card_any_project right (off for every version until the owner turns it on). Without the right the
// refusal names the row and the Config page, and nothing is filed; the run's own project needs no right (absent, or named). With it, the card is in the named project's Backlog exactly as a
// card of the run's own project: idle, numbered by THAT project, created by the agent, from a run, linked from the run's card, its scope and criteria on it. A subtask stays in its
// parent's project; an unknown, archived or system project is refused.
func TestCreateCardNamesAnotherProjectOnlyWithTheRight(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Fields: map[string]string{"description": "ro", "criteria_text": "ro", "criteria_grades": "ro"}, Actions: map[string]bool{"create_card": true}}})
	w.serve()
	if n := toolNames(t, w.session("factory")); !slices.Equal(n, []string{"submit_result", "create_card"}) && !slices.Equal(n, []string{"create_card", "submit_result"}) {
		t.Fatalf("the tools of create_card alone: %v", n)
	}
	inSecond := func() string {
		return w.q(`(SELECT count(*) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='second' AND c.origin_key IS NOT NULL)`)
	}

	out, isErr := createIn(t, w, map[string]any{"title": "Elsewhere", "project": "second"})
	if !isErr || !strings.Contains(out, "Create cards in any project is off for engineer") || !strings.Contains(out, "Settings tab (Agents, engineer, Settings)") {
		t.Fatalf("another project without the right: %v %q, want the refusal naming the row and where it is set", isErr, out)
	}
	if n := inSecond(); n != "0" {
		t.Fatalf("a refused call filed %s cards in the other project", n)
	}
	// the run's own project: absent (today's call) and named, both without the right
	for _, args := range []map[string]any{{"title": "Here"}, {"title": "Here by name", "project": "demo"}} {
		if out, isErr := createIn(t, w, args); isErr || out != "card "+w.q(`(SELECT no FROM ao.cards WHERE origin_key LIKE 'agent:%' ORDER BY id DESC LIMIT 1)`)+" created in the Backlog" {
			t.Fatalf("create_card in the run's own project %v: %v %q", args, isErr, out)
		}
	}
	if got := w.q(`(SELECT string_agg(p.slug||'|'||c.stage_key, ',' ORDER BY c.id) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.origin_key LIKE 'agent:%')`); got != "demo|backlog,demo|backlog" {
		t.Fatalf("the own-project cards: %q", got)
	}

	setAnyProject(w, true)
	if n := toolNames(t, w.session("factory")); len(n) != 2 {
		t.Fatalf("the right is not a tool of its own: %v", n)
	}
	next := w.q(`(SELECT next_card_no FROM ao.projects WHERE slug='second')`)
	out, isErr = createIn(t, w, map[string]any{"title": "Filed in second", "body_md": "from demo", "project": "second", "scope_md": "the scope", "criteria": []string{"one", "two"}})
	if isErr || out != "card "+next+" created in the Backlog of second" {
		t.Fatalf("another project with the right: %v %q", isErr, out)
	}
	got := w.q(`(SELECT c.no||'|'||c.stage_key||'|'||c.state||'|'||(c.created_by=r.agent_id)::text||'|'||(c.origin_key LIKE 'agent:'||r.run_key||':%')::text||'|'||(c.linked_from_card_id=r.card_id)::text||'|'||(c.parent_card_id IS NULL)::text||'|'||c.scope_md
		||'|'||(SELECT count(*) FROM ao.card_criteria k WHERE k.card=c.id) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id, ao.runs r WHERE p.slug='second' AND c.title='Filed in second' AND r.id=$1)`, w.runID)
	if want := next + "|backlog|idle|true|true|true|true|the scope|2"; got != want {
		t.Fatalf("the card in the other project:\n got %q\nwant %q (its number|Backlog|idle|by the agent|from this run|linked from the run's card|not a subtask|scope|criteria)", got, want)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE c.title='Filed in second' AND h.project_id=c.project_id AND h.action='card.scope_edited')`); n != "1" {
		t.Errorf("the scope's history row is in the card's project: %s rows", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.runs r ON r.id=$1 WHERE h.card_id=r.card_id AND h.project_id=r.project_id AND h.action='tool.create_card' AND h.summary='created card `+next+` in the Backlog of second: Filed in second')`, w.runID); n != "1" {
		t.Errorf("the run's card says where the card went: %s rows", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE c.title='Filed in second' AND h.project_id=c.project_id AND h.action='card.created' AND h.summary LIKE 'created by a run of card %-% (project demo)')`); n != "1" {
		t.Errorf("the new card says which run of which project made it: %s rows", n)
	}

	w.pool.Exec(ctxB, `UPDATE ao.projects SET archived_at=now() WHERE slug='check'`)
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"title": "A subtask elsewhere", "project": "second", "subtask": true, "criteria": []string{"x"}}, "a subtask belongs to its parent's project (demo)"},
		{map[string]any{"title": "Nowhere", "project": "no-such-project"}, `there is no project "no-such-project"`},
		{map[string]any{"title": "In the system", "project": "ao"}, "ao is the system project, which has no board"},
		{map[string]any{"title": "In the archive", "project": "check"}, "the project check is archived"},
	} {
		if out, isErr := createIn(t, w, c.args); !isErr || !strings.Contains(out, c.want) {
			t.Errorf("%v: %v %q, want %q", c.args, isErr, out, c.want)
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.cards WHERE origin_key LIKE 'agent:%')`); n != "3" {
		t.Errorf("the run filed %s cards, want 3 (two in its own project, one in second; every refusal none)", n)
	}
}

// A chat of the deputy-owner (a run with no card and no project) files a card only in a project it names, which needs the right: without project it is told it must name one and that the
// right is needed; with the right the card is in the named Backlog, linked from nothing (the chat has no card), and both history rows say where it went and that a chat made it. The right adds
// no tool: the chat is served submit_result and create_card, as its matrix gives.
func TestAChatOfTheDeputyFilesACardOnlyInAProjectItNames(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Fields: map[string]string{"description": "ro", "criteria_text": "ro", "criteria_grades": "ro"}, Actions: map[string]bool{"create_card": true}}})
	if _, err := w.pool.Exec(ctxB, `UPDATE ao.runs SET kind='chat', card_id=NULL, project_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, slot_pool='chat',
		agent_id=(SELECT id FROM ao.agents WHERE name='deputy-owner'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='deputy-owner') WHERE id=$1`, w.runID); err != nil {
		t.Fatal(err)
	}
	w.serve()
	out, isErr := createIn(t, w, map[string]any{"title": "An idea"})
	if !isErr || !strings.Contains(out, "this run has no project, so the card must name one") || !strings.Contains(out, "Create cards in any project") {
		t.Fatalf("a chat's card without project: %v %q", isErr, out)
	}
	if out, isErr := createIn(t, w, map[string]any{"title": "An idea", "project": "second"}); !isErr || !strings.Contains(out, "Create cards in any project is off for deputy-owner") {
		t.Fatalf("a chat names a project without the right: %v %q", isErr, out)
	}

	setAnyProject(w, true)
	if n := toolNames(t, w.session("factory")); len(n) != 2 || !slices.Contains(n, "create_card") {
		t.Fatalf("the chat's tools with the right: %v, want submit_result and create_card", n)
	}
	next := w.q(`(SELECT next_card_no FROM ao.projects WHERE slug='second')`)
	if out, isErr := createIn(t, w, map[string]any{"title": "An idea", "project": "second"}); isErr || out != "card "+next+" created in the Backlog of second" {
		t.Fatalf("a chat with the right: %v %q", isErr, out)
	}
	if got := w.q(`(SELECT p.slug||'|'||c.stage_key||'|'||(c.linked_from_card_id IS NULL)::text||'|'||a.name FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id JOIN ao.actors a ON a.id=c.created_by WHERE c.title='An idea')`); got != "second|backlog|true|deputy-owner" {
		t.Fatalf("the chat's card: %q (project|Backlog|no link|by the deputy)", got)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE run_id=$1 AND card_id IS NULL AND action='tool.create_card' AND summary LIKE '% in the Backlog of second: An idea')`, w.runID); n != "1" {
		t.Errorf("the chat's run says where the card went: %s rows", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE c.title='An idea' AND h.project_id=c.project_id AND h.summary='created by a run with no card: a chat of deputy-owner')`); n != "1" {
		t.Errorf("the new card says a chat of the deputy made it: %s rows", n)
	}
}
