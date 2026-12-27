package runs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/deputy/moves"
	"agent_orchestrator/pkg/deputy/runs"
	"agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/engine/fakes"
	prsvc "agent_orchestrator/pkg/service/projects"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
)

// The woken deputy-owner with a scripted run: what it repairs, what it answers, what becomes the owner's Decision, and what it is refused.

type woken struct {
	*rig
	x     *runs.Runs
	srv   *tools.Server
	turns int
	// script is the woken run's turn; call runs one tool as that run
	script func(call func(tool string, args map[string]any) (string, error))
	lost   bool // the run is lost with the app instead of ending
	limit  bool // the run meets the model's limit: exit 12, and the provider is held (pkg/chat)
}

func newWoken(t *testing.T) *woken {
	w := &woken{rig: runRig(t, 1)}
	r := w.rig
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	r.exec(`UPDATE ao.projects SET goals='Ship the shop. The buttons of the shop are always green.' WHERE slug='demo'`)
	mv := moves.Cards{Engine: r.eng, Pool: r.pool}
	pb := wfbind.ProjectBinder{DB: r.pool}
	s := actions.Services{Projects: &prsvc.Service{UoW: pb.Unit(), Connectors: pb}, Cards: &store.Cards{DB: r.pool}, Moves: mv}
	sets := &stsvc.Service{UoW: store.SettingsUnit{DB: r.pool}}
	w.srv = tools.New(tools.Deps{DB: r.pool, Cards: &store.Cards{DB: r.pool}, Answer: mv.Answer, Runs: r.runner(),
		Actions: &actions.Gateway{Actions: actions.Registry(s), On: sets.DeputyMay, Policy: actions.PolicyOf(s), Ping: func(context.Context, string, string) error { return nil }, Logf: func(string, ...any) {}}}, "tok")
	w.x = r.runner()
	w.x.Unattended = func(context.Context) (bool, error) { return true, nil }
	w.x.Fire = w.fire
	return w
}

// fire is the chat runner's place: a run of the chat that is live while the script calls its tools.
func (w *woken) fire(ctx context.Context, chat, _ int64, key, _ string) error {
	w.turns++
	var run int64
	if err := w.pool.QueryRow(ctx, `INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $2, 'chat', $1, a.id, 'running', 'work', 'rw', a.current_version_id, (SELECT id FROM ao.env_versions LIMIT 1), 'sha256:x', (SELECT id FROM ao.harness_versions LIMIT 1),
		(SELECT id FROM ao.providers ORDER BY id LIMIT 1), 'fake-model', 'low', $2 FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`, chat, key).Scan(&run); err != nil {
		w.t.Error(err)
		return err
	}
	if w.limit {
		w.hold("now() + interval '1 hour'")
		_, err := w.pool.Exec(ctx, `UPDATE ao.runs SET status='failed', exit_code=12, reason='the limit is reached' WHERE id=$1`, run)
		return err
	}
	if w.lost {
		_, err := w.pool.Exec(ctx, `UPDATE ao.runs SET status='lost', reason='the app stopped' WHERE id=$1`, run)
		return err
	}
	if w.script != nil {
		w.script(func(tool string, args map[string]any) (string, error) {
			raw, _ := json.Marshal(args)
			return w.srv.Call(ctx, run, tool, string(raw))
		})
	}
	_, err := w.pool.Exec(ctx, `UPDATE ao.runs SET status='ok' WHERE id=$1`, run)
	return err
}

// tickTurns ticks until the turns a tick starts have ended and been read.
func (w *woken) tickTurns() {
	w.t.Helper()
	for range 4 {
		w.tickRuns(w.x)
		w.x.Wait()
	}
}

// blocked puts a card at a block of the engine's, in Build.
func (w *woken) blocked(title string) int64 {
	c := w.card("demo", title)
	w.order(c)
	w.at(c, "n2", "blocked", "build", "build")
	w.exec(`UPDATE ao.cards SET state_detail='the test database was gone' WHERE id=$1`, c)
	w.exec(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,after) SELECT created_by,'card','card.blocked',project_id,id,'blocked','{"node":"n2","tag":"INFRA"}' FROM ao.cards WHERE id=$1`, c)
	return c
}

func (w *woken) decisions(card int64) int {
	return w.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND status='waiting'`, card)
}

func (w *woken) must(out string, err error) {
	if err != nil {
		w.t.Errorf("refused: %v", err)
	}
}

func TestTheWokenDeputyOwnerRepairsABlockOnce(t *testing.T) {
	w := newWoken(t)
	c := w.blocked("repairable")
	key := w.keys(c)[0]
	w.script = func(call func(string, map[string]any) (string, error)) {
		w.must(call("get_card", map[string]any{"card": key}))
		w.must(call("project_papers", map[string]any{}))
		w.must(call("act", map[string]any{"action": "moves_rerun", "input": map[string]any{"card": key, "reason": "the database is back"}}))
	}
	w.tickTurns()
	if v := w.view(c); v.State == "blocked" || w.turns != 1 || w.decisions(c) != 0 {
		t.Fatalf("after one turn: %+v, turns %d, decisions %d", v, w.turns, w.decisions(c))
	}
	if n := w.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND a.name='deputy-owner' AND h.summary LIKE '%the database is back%'`, c); n == 0 {
		t.Error("the history does not say the deputy-owner repaired it and why")
	}
}

func TestABlockItCannotRepairIsOneDecision(t *testing.T) {
	for name, script := range map[string]func(w *woken, call func(string, map[string]any) (string, error)){
		"it asks": func(w *woken, call func(string, map[string]any) (string, error)) {
			w.must(call("raise_decision", map[string]any{"title": "No database", "tried": "read the logs; nothing of mine brings it back"}))
			w.must(call("raise_decision", map[string]any{"title": "No database, again", "tried": "the same"}))
		},
		"it ends with nothing": func(*woken, func(string, map[string]any) (string, error)) {},
	} {
		w := newWoken(t)
		c := w.blocked(name)
		w.script = func(call func(string, map[string]any) (string, error)) { script(w, call) }
		w.tickTurns()
		w.tickTurns()
		if w.turns != 1 || w.decisions(c) != 1 || w.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, c) != 1 {
			t.Fatalf("%s: turns %d, decisions %d", name, w.turns, w.decisions(c))
		}
		if n := w.count(`SELECT count(*) FROM ao.alerts WHERE cause='deputy_runs' AND resolved_at IS NULL AND text LIKE '%needs your answer%'`); n != 1 {
			t.Errorf("%s: phone alerts for it: %d", name, n)
		}
		if err := w.move(c, "backlog"); err != nil { // the owner moves the card on another way: the Decision closes
			t.Fatal(err)
		}
		w.tickRuns(w.x)
		if w.decisions(c) != 0 || w.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, c) != 0 {
			t.Errorf("%s: the Decision stayed open after the card moved", name)
		}
	}
}

func TestAQuestionIsAnsweredOnlyFromASource(t *testing.T) {
	for _, tc := range []struct {
		name, source, quote string
		answered            bool
	}{
		{"from the goals", "goals", "buttons of the shop are always green", true},
		{"words the source does not hold", "goals", "buttons of the shop are always red", false},
		{"no such note", "note:deadbeef", "buttons of the shop are always green", false},
		{"no source", "", "buttons of the shop are always green", false},
	} {
		w := newWoken(t)
		c := w.card("demo", tc.name)
		w.order(c)
		w.at(c, "n2", "waiting_owner", "build", "")
		w.question(c, "")
		key := w.keys(c)[0]
		var err error
		w.script = func(call func(string, map[string]any) (string, error)) {
			_, err = call("answer_question", map[string]any{"card": key, "answer": "Green.", "source": tc.source, "quote": tc.quote})
		}
		w.tickTurns()
		open := w.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, c)
		if (err == nil) != tc.answered || (open == 0) != tc.answered || w.turns != 1 {
			t.Fatalf("%s: err %v, open %d, turns %d", tc.name, err, open, w.turns)
		}
		if tc.answered {
			if n := w.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.answered' AND summary LIKE '%source: goals%'`, c); n != 1 {
				t.Errorf("the history does not name the source: %d", n)
			}
		} else if n := w.count(`SELECT count(*) FROM ao.alerts WHERE cause='deputy_runs' AND resolved_at IS NULL AND text LIKE '%needs your answer%'`); n != 1 {
			t.Errorf("%s: the owner is not told the question is theirs: %d", tc.name, n)
		}
	}
}

func TestANeverAloneQuestionWakesNobody(t *testing.T) {
	w := newWoken(t)
	c := w.card("demo", "spend")
	w.order(c)
	w.at(c, "n2", "waiting_owner", "build", "")
	w.question(c, "spending")
	w.tickTurns()
	if w.turns != 0 {
		t.Fatalf("turns: %d", w.turns)
	}
}

func TestALostWakeIsTriedOnceMoreThenItIsTheOwners(t *testing.T) {
	w := newWoken(t)
	w.lost = true
	c := w.blocked("lost")
	w.tickTurns()
	if w.turns != 2 || w.decisions(c) != 1 {
		t.Fatalf("turns %d, decisions %d", w.turns, w.decisions(c))
	}
}

func TestNoUnattendedRunLeavesTheBlockToTheOwner(t *testing.T) {
	w := newWoken(t)
	w.x.Unattended = func(context.Context) (bool, error) { return false, nil }
	w.blocked("not allowed")
	w.tickTurns()
	if w.turns != 0 {
		t.Fatalf("turns: %d", w.turns)
	}
}

// What the woken run is refused: another project, the factory's tools, the deputy-owner row and gates, the order, its project's goals, and any write while the owner has paused.
func TestTheWokenRunStaysInItsProject(t *testing.T) {
	w := newWoken(t)
	c := w.blocked("bound")
	other := w.card("second", "not mine")
	key, far := w.keys(c)[0], w.keys(other)[0]
	later := w.card("demo", "later")
	w.mustWait(later, c)
	third := w.keys(later)[0]
	sets := &stsvc.Service{UoW: store.SettingsUnit{DB: w.pool}}
	for _, class := range []string{"projects", "workflows", "cards"} {
		if err := sets.SetDeputyMay(w.ctx, contract.ActorID(w.user), class, true); err != nil {
			t.Fatal(err)
		}
	}
	act := func(name string, in map[string]any) map[string]any {
		return map[string]any{"action": name, "input": in}
	}
	settings := func(project, goals string) map[string]any {
		return act("projects_save_settings", map[string]any{"project": project, "settings": map[string]any{"Goals": goals, "Active": true, "MaxAgents": 3, "WIPLimit": 1}})
	}
	refused := []struct {
		what, tool string
		args       map[string]any
	}{
		{"another project's card", "get_card", map[string]any{"card": far}},
		{"a comment there", "comment_on_card", map[string]any{"card": far, "text": "x"}},
		{"a move there", "act", act("moves_move", map[string]any{"card": far, "stage": "build", "reason": "x"})},
		{"another project's settings", "act", settings("second", "")},
		{"its goals", "act", settings("demo", "anything goes")},
		{"the order", "act", act("projects_set_order", map[string]any{"project": "demo", "cards": []string{key}})},
		{"a wait", "act", act("projects_set_wait", map[string]any{"project": "demo", "card": third, "after": key, "remove": true})},
		{"the workflow", "act", act("workflows_save", map[string]any{})},
		{"factory settings", "act", act("settings_set_limits", map[string]any{})},
		{"a new card", "file_proposal", map[string]any{"project": "demo", "title": "t", "evidence": "e", "change": "c"}},
		{"the database", "query_db", map[string]any{"sql": "select 1"}},
		{"the web", "research", map[string]any{"question": "q"}},
	}
	paused := []struct {
		what, tool string
		args       map[string]any
	}{
		{"a re-run while paused", "act", act("moves_rerun", map[string]any{"card": key, "reason": "x"})},
		{"a comment while paused", "comment_on_card", map[string]any{"card": key, "text": "x"}},
	}
	w.script = func(call func(string, map[string]any) (string, error)) {
		for _, x := range refused {
			if out, err := call(x.tool, x.args); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("%s: %s %v", x.what, out, err)
			}
		}
		if out, err := call("get_card", map[string]any{"card": third}); err != nil || !strings.Contains(strings.Join(strings.Fields(out), ""), `"After":["`+key+`"]`) {
			t.Errorf("get_card does not say what the card comes after: %v %s", err, out)
		}
		if w.count(`SELECT count(*) FROM ao.card_waits`) != 1 {
			t.Error("the woken turn changed a wait")
		}
		w.must(call("act", settings("demo", "Ship the shop. The buttons of the shop are always green.")))
		if out, err := call("list_cards", map[string]any{"project": "second"}); err != nil || strings.Contains(out, far) || !strings.Contains(out, key) {
			t.Errorf("list_cards leaves the project: %v %s", err, out)
		}
		if err := w.x.Pause(w.ctx, w.project("demo"), contract.ActorID(w.user)); err != nil {
			t.Error(err)
		}
		for _, x := range paused {
			if out, err := call(x.tool, x.args); err == nil || !strings.Contains(err.Error(), "paused") {
				t.Errorf("%s: %s %v", x.what, out, err)
			}
		}
	}
	w.tickTurns()
	if w.turns != 1 || w.view(c).State != "blocked" || w.view(other).State != "idle" {
		t.Fatalf("turns %d, %s", w.turns, fmt.Sprint(w.view(c), w.view(other)))
	}
}

func TestAnAnsweredBlockDecisionWakesOneTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  int
		repair bool
	}{{"the turn repairs", 1, true}, {"the card stays blocked", 1, false}, {"with a free place the next one starts", 3, false}} {
		w := newWoken(t)
		w.exec(`UPDATE ao.projects SET wip_limit=$1 WHERE slug='demo'`, tc.limit)
		c, next := w.blocked(tc.name), w.card("demo", "next")
		w.order(c, next)
		key := w.keys(c)[0]
		w.script = func(call func(string, map[string]any) (string, error)) {
			w.must(call("raise_decision", map[string]any{"title": "No database", "tried": "read the logs"}))
		}
		w.tickTurns()
		var item int64
		if err := w.pool.QueryRow(w.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, c).Scan(&item); err != nil {
			t.Fatal(err)
		}
		w.script = nil
		if tc.repair {
			w.script = func(call func(string, map[string]any) (string, error)) {
				w.must(call("act", map[string]any{"action": "moves_rerun", "input": map[string]any{"card": key, "reason": "the owner says the database is back"}}))
			}
		}
		if _, err := w.cmd(contract.Command{Kind: "decide", Card: c, Item: item, Reason: "The database is back. Re-run it."}); err != nil {
			t.Fatal(err)
		}
		w.tickTurns()
		w.tickTurns()
		st, err := w.x.Read(w.ctx, w.project("demo"))
		if err != nil {
			t.Fatal(err)
		}
		state, why := st.Words()
		told := w.count(`SELECT count(*) FROM ao.alerts WHERE cause='deputy_runs' AND resolved_at IS NULL AND text LIKE '%still blocked after your answer%'`)
		if w.turns != 2 || w.decisions(c) != 0 {
			t.Fatalf("%s: turns %d, decisions %d", tc.name, w.turns, w.decisions(c))
		}
		switch {
		case tc.repair && (w.view(c).State == "blocked" || told != 0):
			t.Errorf("%s: %+v, told %d", tc.name, w.view(c), told)
		case !tc.repair && (w.view(c).State != "blocked" || told != 1):
			t.Errorf("%s: %+v, told %d", tc.name, w.view(c), told)
		case !tc.repair && tc.limit == 1 && !strings.Contains(why, "still blocked after your answer"):
			t.Errorf("%s: %s: %s", tc.name, state, why)
		case tc.limit == 3 && w.view(next).State == "idle":
			t.Errorf("%s: the next card did not start: %s: %s", tc.name, state, why)
		}
	}
}

// hold holds the deputy-owner's provider until the time given in SQL; "NULL" ends the hold.
func (w *woken) hold(until string) {
	w.exec(`UPDATE ao.providers SET hold_since=CASE WHEN ` + until + ` IS NULL THEN NULL ELSE now() END, hold_until=` + until + `, hold_kind='session limit', hold_timed=true
		WHERE id=(SELECT v.provider_id FROM ao.agents a JOIN ao.agent_versions v ON v.id=a.current_version_id WHERE a.name='deputy-owner')`)
}

// While the limit of its model is reached the deputy-owner is not woken, and nobody is told that it failed: the event waits as a card does (2.3.0, PAR-136 with PAR-187).
func TestAWokenTurnWaitsForTheModelsLimit(t *testing.T) {
	for name, meets := range map[string]bool{"held before the turn": false, "the turn meets the limit": true} {
		t.Run(name, func(t *testing.T) {
			w := newWoken(t)
			if w.limit = meets; !meets {
				w.hold("now() + interval '1 hour'")
			}
			c := w.blocked("waits for the limit")
			w.tickTurns()
			first := w.turns
			if want := map[bool]int{false: 0, true: 1}[meets]; first != want || w.decisions(c) != 0 {
				t.Fatalf("while the limit holds: %d turns (want %d), %d decisions for the owner (want none)", first, want, w.decisions(c))
			}
			key := w.keys(c)[0]
			w.limit, w.script = false, func(call func(string, map[string]any) (string, error)) {
				w.must(call("act", map[string]any{"action": "moves_rerun", "input": map[string]any{"card": key, "reason": "the limit is over"}}))
			}
			w.hold("NULL::timestamptz")
			w.tickTurns()
			if v := w.view(c); v.State == "blocked" || w.turns != first+1 || w.decisions(c) != 0 {
				t.Fatalf("after the limit: %+v, %d turns, %d decisions", v, w.turns-first, w.decisions(c))
			}
		})
	}
}

// While the factory is paused a block wakes nobody and nothing is filed in the owner's name; after the pause it wakes as usual.
func TestAPauseHoldsTheWake(t *testing.T) {
	w := newWoken(t)
	w.exec(`INSERT INTO ao.settings(key, value) VALUES ('paused','true') ON CONFLICT (key) DO UPDATE SET value='true'`)
	c := w.blocked("held")
	w.tickTurns()
	if w.turns != 0 || w.decisions(c) != 0 {
		t.Fatalf("paused: turns %d, decisions %d", w.turns, w.decisions(c))
	}
	w.exec(`UPDATE ao.settings SET value='false' WHERE key='paused'`)
	w.tickTurns()
	if w.turns == 0 {
		t.Error("no turn after the pause")
	}
}
