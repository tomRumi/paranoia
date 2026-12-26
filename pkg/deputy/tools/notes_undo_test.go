package tools

import (
	"context"
	"os"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
)

// The down lines of 0765 run one by one on a database that holds notes and has the role file applied, and leave the notes' text closed to query_db.
func TestTheDownLinesOfMemoryNotesRunAndKeepTheirTextClosed(t *testing.T) {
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
		`INSERT INTO ao.chats(agent_id, created_by) SELECT id, 1 FROM ao.agents WHERE name='deputy-owner'`,
		`INSERT INTO ao.chats(agent_id, created_by, decides_notes, notes_of) SELECT id, 1, true, 1 FROM ao.agents WHERE name='deputy-owner'`,
		`INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
			SELECT 'chat:d', 'chat', 2, a.id, 'ok', 'work', 'ro', a.current_version_id, (SELECT id FROM ao.env_versions LIMIT 1), 'x', (SELECT id FROM ao.harness_versions LIMIT 1),
			(SELECT id FROM ao.providers ORDER BY id LIMIT 1), 'm', 'low', 'c' FROM ao.agents a WHERE a.name='deputy-owner'`,
		`INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, kind, status) SELECT 1, id, 'toolserver', 'agent_memory', 'learn', '{"text":"NOTE-TEXT"}', 'note', s FROM ao.runs, unnest(ARRAY['queued','done']) s`,
		`INSERT INTO ao.messages(chat_id, role, body, created_by, memory_note) VALUES (1, 'system', 'kept NOTE-TEXT', 1, true)`,
		`INSERT INTO ao.messages(chat_id, role, body, created_by) VALUES (2, 'user', 'decide NOTE-TEXT', 1)`,
		`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, args_redacted, status) SELECT id, 'deputy_tools', 'decide_notes', 'write', true, '{"reason":"NOTE-TEXT"}', 'ok' FROM ao.runs`,
	} {
		exec(q)
	}
	raw, err := os.ReadFile("../../../migrations/0765_memory_notes.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if sql, ok := strings.CutPrefix(line, "-- down: "); ok {
			exec(sql)
		}
	}
	var gone, others int
	if err := admin.QueryRow(ctx, `SELECT count(*) FILTER (WHERE version=765), count(*) FILTER (WHERE version=764) FROM ao.schema_version`).Scan(&gone, &others); err != nil || gone != 0 || others != 1 {
		t.Errorf("after the undo schema_version has %d rows of this migration and %d of the one before it: %v", gone, others, err)
	}
	exec(`SET ROLE ao_query`)
	for _, table := range []string{"proposals", "messages", "tool_calls"} {
		var n int
		col := map[string]string{"proposals": "args::text", "messages": "body", "tool_calls": "args_redacted::text"}[table]
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM ao.`+table+` WHERE `+col+` LIKE '%NOTE-TEXT%'`).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s: %d rows with a note's text are readable after the undo", table, n)
		}
	}
}
