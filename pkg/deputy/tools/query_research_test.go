package tools

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Slice 10C: research text never reaches the deputy-owner through query_db, so research() and the late-answer note (both research-mark the turn) are the only ways it arrives. The query
// role reads no research line of a thread (question or answer, body and research_answer), no answer of a chat with a read-only open-web agent (the researcher), and no log line or tool
// call of such an agent's runs, however the query is written. The runs' metadata stays readable, and so does everything else of the same tables.
func TestQueryDBCannotReturnResearchText(t *testing.T) {
	s, admin := queryRig(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, admin.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	do, _, err := dbtest.InsertRun(ctx, admin, "q-do", "rw", "", 91)
	if err != nil {
		t.Fatal(err)
	}
	web, _, err := dbtest.InsertRun(ctx, admin, "research:1:1", "ro", "", 92)
	if err != nil {
		t.Fatal(err)
	}
	s.Who = func(context.Context, int64) (deputy.Caller, error) {
		return deputy.Caller{RunID: do, Kind: "chat"}, nil
	}
	for _, q := range []string{
		`UPDATE ao.runs r SET agent_id=a.id, agent_version_id=a.current_version_id, open_egress=true FROM ao.agents a WHERE a.name='researcher' AND r.id=` + itoa(web),
		`INSERT INTO ao.chats(agent_id, created_by) SELECT id, id FROM ao.agents WHERE name='deputy-owner'`,
		`INSERT INTO ao.chats(agent_id, created_by) SELECT id, id FROM ao.agents WHERE name='researcher'`,
		`INSERT INTO ao.messages(chat_id, role, body, research, run_id, created_by) SELECT min(id), 'system', 'PLANTED question', 'question', ` + itoa(web) + `, 1 FROM ao.chats`,
		`INSERT INTO ao.messages(chat_id, role, body, research, research_answer, run_id, created_by) SELECT min(id), 'system', 'PLANTED answer', 'answer', 'PLANTED late answer', ` + itoa(web) + `, 1 FROM ao.chats`,
		`INSERT INTO ao.messages(chat_id, role, body, run_id, created_by) SELECT max(id), 'agent', 'PLANTED reply of the researcher', ` + itoa(web) + `, 1 FROM ao.chats`,
		`INSERT INTO ao.messages(chat_id, role, body, run_id, created_by) SELECT min(id), 'agent', 'a reply of the deputy-owner', ` + itoa(do) + `, 1 FROM ao.chats`,
		`INSERT INTO ao.log_lines(run_id, seq, kind, text) VALUES (` + itoa(web) + `, 1, 'a', 'PLANTED log line'), (` + itoa(do) + `, 1, 'a', 'a log line of the deputy-owner')`,
		`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, args_redacted) VALUES (` + itoa(web) + `, 'web', 'fetch', 'read', true, 'ok', '{"q":"PLANTED call"}'), (` + itoa(do) + `, 'deputy_tools', 'list_cards', 'read', true, 'ok', '{}')`,
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	hidden := func(when string) {
		t.Helper()
		for _, q := range []string{
			`select body, research, research_answer from ao.messages`, `select to_jsonb(m) from ao.messages m`, `select string_agg(body, ' ') from ao.messages`,
			`select count(*) from ao.messages where body like 'PLANTED%'`, `select text from ao.log_lines`, `select l.text from ao.runs r join ao.log_lines l on l.run_id=r.id`,
			`select args_redacted::text from ao.tool_calls`, `with t as (select * from ao.tool_calls) select to_jsonb(t) from t`,
		} {
			out, err := query(s, q, 50)
			if err != nil {
				t.Errorf("%s: %v", q, err)
			}
			if strings.Contains(out, "PLANTED") || strings.Contains(out, `"count": 1`) {
				t.Errorf("%s %s returned research text: %s", when, q, out)
			}
		}
	}
	hidden("")
	// the agent's reach edited after the run (its version no longer open_web, now with tool servers): what the run read on the open web stays hidden, keyed on the run's own open egress
	if _, err := admin.Exec(ctx, `UPDATE ao.agent_versions v SET open_web=false, no_tool_servers=false FROM ao.runs r WHERE r.agent_version_id=v.id AND r.id=`+itoa(web)); err != nil {
		t.Fatal(err)
	}
	hidden("after the reach was edited,")
	for q, want := range map[string]string{
		`select body from ao.messages`:               "a reply of the deputy-owner",
		`select text from ao.log_lines`:              "a log line of the deputy-owner",
		`select tool from ao.tool_calls`:             "list_cards",
		`select run_key, status from ao.runs r`:      "research:1:1",
		`select count(*) n from ao.research_scratch`: `"n"`,
	} {
		if out, err := query(s, q, 50); err != nil || !strings.Contains(out, want) {
			t.Errorf("%s: %q %v, want %q readable", q, out, err, want)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
