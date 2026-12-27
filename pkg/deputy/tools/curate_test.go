package tools

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/seed"
)

type curated struct{ calls []string }

func (c *curated) Decide(_ context.Context, _ int64, note, verdict string) (string, error) {
	c.calls = append(c.calls, verdict+" "+note)
	return "ok", nil
}
func (c *curated) SubmitPages(_ context.Context, _ int64, answer string) (string, error) {
	c.calls = append(c.calls, "submit "+answer)
	return "ok", nil
}

// The two tools of a curation run serve that run alone, of the right step, with a session nobody typed into and no open web or research; a curation run has no other tool.
func TestTheCurationToolsServeACurationRunAlone(t *testing.T) {
	c := &curated{}
	s := New(Deps{Curate: c}, "tok")
	good := deputy.Caller{RunID: 1, ChatID: 7, Curates: "decide"}
	for name, by := range map[string]deputy.Caller{
		"any other run": {RunID: 1}, "typed into": {Curates: "decide", Asked: true}, "open web": {Curates: "decide", OpenEgress: true}, "research": {Curates: "decide", ResearchMarked: true},
	} {
		if _, err := s.curateNote(context.Background(), by, json.RawMessage(`{"id":"a","verdict":"verify","reason":"r"}`)); err == nil || !strings.HasPrefix(err.Error(), "refused") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := s.submitPages(context.Background(), by, json.RawMessage(`{"answer":"{}"}`)); err == nil || !strings.HasPrefix(err.Error(), "refused") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(c.calls) != 0 {
		t.Fatalf("a refused call was made: %v", c.calls)
	}
	if _, err := s.curateNote(context.Background(), good, json.RawMessage(`{"id":"a","verdict":"retire","reason":"r"}`)); err != nil || len(c.calls) != 1 {
		t.Errorf("%v %v", err, c.calls)
	}
	for _, x := range []struct {
		by   deputy.Caller
		tool string
		ok   bool
	}{
		{good, contract.CurateNoteTool, true}, {good, contract.SubmitPagesTool, false}, {good, "move_card", false}, {good, "query_db", false}, {good, contract.DecideNotesTool, false},
		{deputy.Caller{Curates: "merge"}, contract.SubmitPagesTool, true}, {deputy.Caller{Curates: "merge"}, contract.CurateNoteTool, false},
		{deputy.Caller{}, contract.CurateNoteTool, false}, {deputy.Caller{}, contract.SubmitPagesTool, false}, {deputy.Caller{Decides: true}, contract.CurateNoteTool, false},
		{good, "record_look", false}, {deputy.Caller{Look: true}, contract.CurateNoteTool, false}, {deputy.Caller{Look: true}, contract.SubmitPagesTool, false},
	} {
		if err := onlyDecides(x.by, x.tool); (err == nil) != x.ok {
			t.Errorf("%+v calling %s: %v", x.by, x.tool, err)
		}
	}
}

// The down lines of 0768 run one by one on a database with the role file applied: the duty's schedule is gone, the record stays, and a curation run's text stays closed to query_db.
func TestTheDownLinesOfMemoryCurationRunAndKeepTheRecord(t *testing.T) {
	ctx := context.Background()
	s, admin := queryRig(t)
	if _, err := seed.Apply(ctx, s.DB, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO ao.chats(agent_id, created_by, curates_project, curates_step) SELECT a.id, 1, (SELECT id FROM ao.projects LIMIT 1), 'decide' FROM ao.agents a WHERE a.name='deputy-owner'`,
		`INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, result)
			SELECT 'chat:c', 'chat', (SELECT max(id) FROM ao.chats), a.id, 'ok', 'work', 'ro', a.current_version_id, (SELECT id FROM ao.env_versions LIMIT 1), 'x', (SELECT id FROM ao.harness_versions LIMIT 1),
			(SELECT id FROM ao.providers ORDER BY id LIMIT 1), 'm', 'low', 'c', '"NOTE-TEXT"' FROM ao.agents a WHERE a.name='deputy-owner'`,
		`INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT max(id), 'user', 'decide NOTE-TEXT', 1 FROM ao.chats`,
		`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, args_redacted, status) SELECT id, 'deputy_tools', 'curate_note', 'read', true, '{"reason":"NOTE-TEXT"}', 'ok' FROM ao.runs`,
		`INSERT INTO ao.memory_record(project_id, note, state, who, body) SELECT id, 'n1', 'verified', 'deputy-owner', 'NOTE-TEXT' FROM ao.projects LIMIT 1`,
		`INSERT INTO ao.schedules(name, prompt, spec, next_run_at, created_by, duty) VALUES('memory', 'p', 'daily at 04:17', now(), 1, 'memory')`,
	} {
		exec(q)
	}
	raw, err := os.ReadFile("../../../migrations/0768_memory_curation.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if sql, ok := strings.CutPrefix(line, "-- down: "); ok {
			exec(sql)
		}
	}
	var version, records, schedules int
	if err := admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.schema_version WHERE version=768), (SELECT count(*) FROM ao.memory_record), (SELECT count(*) FROM ao.schedules WHERE removed_at IS NULL AND name='memory')`).
		Scan(&version, &records, &schedules); err != nil || version != 0 || records != 1 || schedules != 0 {
		t.Errorf("after the undo: %d schema rows, %d records, %d schedules: %v", version, records, schedules, err)
	}
	exec(`SET ROLE ao_query`)
	for table, col := range map[string]string{"messages": "body", "tool_calls": "args_redacted::text", "runs": "result::text"} {
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM ao.`+table+` WHERE `+col+` LIKE '%NOTE-TEXT%'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d rows with a note's text are readable after the undo: %v", table, n, err)
		}
	}
	if _, err := admin.Exec(ctx, `SELECT 1 FROM ao.memory_record`); err == nil {
		t.Error("the record is readable through query_db after the undo")
	}
}

// What an answer may rest on: the notes the owner verified, listed, merged, or verified before this change; never one only the deputy-owner verified, one nobody recorded, or one the
// owner retired or stopped.
func TestAnAnswerRestsOnlyOnWhatTheOwnerVerified(t *testing.T) {
	ctx := context.Background()
	s, _ := queryRig(t)
	if _, err := seed.Apply(ctx, s.DB, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	by := deputy.Caller{}
	if err := s.DB.QueryRow(ctx, `SELECT id, slug FROM ao.projects WHERE slug='demo'`).Scan(&by.Project, &by.Slug); err != nil {
		t.Fatal(err)
	}
	n := func(id, status string) memory.Note {
		return memory.Note{ID: "notes/x/" + id, Short: id, Text: "text of " + id, Status: status}
	}
	list := []memory.Note{n("before", "active"), n("staged", "unverified")}
	s.Notes = func(context.Context, string) ([]memory.Note, error) { return list, nil }
	grounds := func() string {
		p, err := s.papersOf(ctx, by)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range p.Notes {
			if !has(p, "note:"+x.ID, x.Text) || x.Text != "text of "+x.ID {
				t.Errorf("note %s with text %q", x.ID, x.Text)
			}
			out = append(out, x.ID)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if got := grounds(); got != "before" {
		t.Fatalf("what was verified before the change: %q", got)
	}
	list = append(list, n("ownver", "active"), n("depver", "active"), n("norec", "active"))
	for _, r := range [][3]string{{"ownver", "verified", "owner"}, {"depver", "verified", "deputy-owner"}, {"depmer", "merged", "deputy-owner"},
		{"ownmer", "merged", "owner"}, {"ownsto", "merged", "owner"}, {"ownret", "retired", "owner"}} {
		if _, err := s.DB.Exec(ctx, `INSERT INTO ao.memory_record(project_id,note,state,who,body) VALUES ($1,$2,$3,$4,$5)`, by.Project, r[0], r[1], r[2], "text of "+r[0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.Exec(ctx, `UPDATE ao.memory_record SET stopped_at=now() WHERE note='ownsto'`); err != nil {
		t.Fatal(err)
	}
	if got := grounds(); got != "before ownmer ownver" {
		t.Errorf("grounds: %q", got)
	}
}
