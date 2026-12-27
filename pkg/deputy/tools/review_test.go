package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The run the weekly review fired only reads, comments and proposes, and its proposal names evidence and a figure; a turn the owner types in the same chat is an ordinary chat.
func TestTheWeeklyReviewOnlyProposes(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	one := func(q string, args ...any) (id int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return
	}
	evidence, card, err := dbtest.InsertRun(ctx, pool, "evidence", "ro", "", 901)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE ao.cards c SET workflow_version_id=w.current_version_id FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE c.id=$1 AND p.id=c.project_id`, card)
	exec(`UPDATE ao.runs r SET status='ok', started_at=now()-interval '1 hour', ended_at=now(), workflow_version_id=c.workflow_version_id FROM ao.cards c WHERE r.id=$1 AND c.id=$2`, evidence, card)
	schedule := one(`INSERT INTO ao.schedules(name,prompt,spec,enabled,next_run_at,created_by,duty) SELECT 'Weekly review','p','daily at 06:00',true,now(),id,'review' FROM ao.actors WHERE name='deputy-owner' RETURNING id`)
	chat := one(`INSERT INTO ao.chats(agent_id,title,created_by,schedule_id) SELECT a.id,'r',a.id,$1 FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`, schedule)
	say := func() {
		exec(`INSERT INTO ao.messages(chat_id,role,body,created_by) SELECT c.id,'user','m',c.created_by FROM ao.chats c WHERE c.id=$1`, chat)
	}
	newest := func() int64 { return one(`SELECT max(id) FROM ao.messages WHERE chat_id=$1`, chat) }
	// the run of a message, under the key a chat turn gets
	run := func(no int, message int64) int64 {
		key := fmt.Sprintf("chat:%d:m%d", chat, message)
		id, _, err := dbtest.InsertRun(ctx, pool, key, "ro", "", no)
		if err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE ao.runs SET kind='chat', card_id=NULL, chat_id=$2, status='running', agent_id=(SELECT id FROM ao.agents WHERE name='deputy-owner') WHERE id=$1`, id, chat)
		return id
	}
	say()
	first := newest()
	say() // typed before the fired run's row exists: the fence stays on it
	fired := run(902, first)

	var changed []string
	var acts []actions.Action
	writes := []string{"instructions_save", "skills_save", "workflows_save", "memory_rule_add", "cards_create"}
	for _, name := range append([]string{"cards_list"}, writes...) {
		acts = append(acts, actions.Action{Name: name, Class: "x", Calls: "x.X", Read: name == "cards_list", Description: "d", Schema: `{"type":"object"}`,
			Target: func(json.RawMessage) (actions.Target, error) {
				return actions.Target{Kind: actions.KindSetting, Name: "x"}, nil
			},
			Run: func(context.Context, contract.ActorID, json.RawMessage) (actions.Done, error) {
				changed = append(changed, name)
				return actions.Done{Summary: "done"}, nil
			}})
	}
	s := New(Deps{DB: pool, Cards: &store.Cards{DB: pool}, Actions: &actions.Gateway{Actions: acts,
		On: func(context.Context, string) (bool, error) { return true, nil }, Policy: func(context.Context, actions.Target) error { return nil }}}, "tok")
	call := func(run int64, name, args string) (string, error) { return s.Call(ctx, run, name, args) }

	for _, name := range writes {
		if _, err := call(fired, "act", `{"action":"`+name+`","input":{}}`); err == nil || !strings.Contains(err.Error(), "weekly review") {
			t.Errorf("act %s in the review: %v", name, err)
		}
	}
	if _, err := call(fired, "start_check", `{"card":"DEMO-901"}`); err == nil || !strings.Contains(err.Error(), "weekly review") {
		t.Errorf("start_check in the review: %v", err)
	}
	if _, err := call(fired, "act", `{"action":"cards_list","input":{}}`); err != nil {
		t.Errorf("a read in the review: %v", err)
	}
	if len(changed) != 1 || changed[0] != "cards_list" {
		t.Errorf("ran: %v", changed)
	}
	if _, err := call(fired, "comment_on_card", `{"card":"DEMO-901","text":"seen"}`); err != nil {
		t.Errorf("a comment in the review: %v", err)
	}
	plain := `{"project":"demo","title":"Say it","evidence":"e","change":"c"}`
	if _, err := call(fired, "file_proposal", plain); err == nil || !strings.Contains(err.Error(), "evidence cards") {
		t.Errorf("no evidence cards: %v", err)
	}
	step := "Do the work"
	out, err := call(fired, "file_proposal", `{"project":"demo","title":"Say it","evidence":"e","change":"c","cards":["DEMO-901"],"figure":{"name":"failed_runs","project":"demo","step":"`+step+`"}}`)
	if err != nil || !strings.Contains(out, "Filed DEMO-") {
		t.Fatalf("a filing of the review: %q %v", out, err)
	}
	var body string
	if err := pool.QueryRow(ctx, `SELECT c.body_md FROM ao.cards c JOIN ao.card_proposals x ON x.card_id=c.id`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Evidence cards\n\nDEMO-901", "share of runs that failed", "Before: 0% (0 of 1 run)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the card lacks %q:\n%s", want, body)
		}
	}

	exec(`UPDATE ao.runs SET status='ok' WHERE id=$1`, fired)
	typed := run(903, newest())
	if _, err := call(typed, "act", `{"action":"instructions_save","input":{}}`); err != nil {
		t.Errorf("a turn the owner typed afterwards: %v", err)
	}
	if _, err := call(typed, "file_proposal", `{"project":"demo","title":"From the chat","evidence":"e","change":"c"}`); err != nil {
		t.Errorf("in chat both are optional: %v", err)
	}
}
