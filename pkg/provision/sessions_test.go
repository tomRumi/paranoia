package provision_test

import (
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store/dbtest"
)

// Archiving a project ends the open chat sessions about it, and their access with them, in the same step (PAR-110).
func TestArchiveEndsTheProjectsChatSessions(t *testing.T) {
	ctx, pool, by := seeded(t)
	var chat, other int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id) SELECT a.id, $1, p.id FROM ao.agents a, ao.projects p WHERE a.name='deputy-owner' AND p.slug='demo' RETURNING id`, by).Scan(&chat); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, $1 FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`, by).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH s AS (INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy) VALUES ('shop','http','https://shop.example.com/mcp','gateway_allowlist') RETURNING id)
		INSERT INTO ao.session_access(chat_id, server_id, reason, state) SELECT $1, id, 'look', 'allowed' FROM s`, chat); err != nil {
		t.Fatal(err)
	}
	if err := provision.Archive(ctx, pool, "demo", by); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT concat_ws(' ', (SELECT ended_why||' '||array_to_string(ending,',') FROM ao.chats WHERE id=$1),
		(SELECT state FROM ao.session_access WHERE chat_id=$1), (SELECT CASE WHEN ended_at IS NULL THEN 'other-open' ELSE 'other-ended' END FROM ao.chats WHERE id=$2))`, chat, other).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "project session access ended other-open" {
		t.Fatalf("after the archive: %q", got)
	}
}

// Deleting a project takes what its sessions said with it: their pictures go to the trash and the words of their research runs, which are no run of the project, are removed (PAR-110).
func TestDeleteRemovesWhatTheProjectsSessionsSaidAndTheirPictures(t *testing.T) {
	ctx, pool, by := seeded(t)
	caller, _, err := dbtest.InsertRun(ctx, pool, "session-turn", "ro", "", 901)
	if err != nil {
		t.Fatal(err)
	}
	research, _, err := dbtest.InsertRun(ctx, pool, fmt.Sprintf("research:%d:1", caller), "ro", "", 902)
	if err != nil {
		t.Fatal(err)
	}
	var chat int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id) SELECT a.id, $1, p.id FROM ao.agents a, ao.projects p WHERE a.name='deputy-owner' AND p.slug='demo' RETURNING id`, by).Scan(&chat); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		// a session's turn is a run of its project; a research run is the system project's and has no chat
		`UPDATE ao.runs SET kind='chat', card_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, status='ok', ended_at=now(), result='{"summary":"said-in-a-session"}',
			chat_id=CASE WHEN id=$1 THEN $3::bigint END WHERE id IN ($1,$2)`,
		`UPDATE ao.runs SET project_id=s.id, goals_version_id=NULL, env_version_id=e.current_version_id FROM ao.projects s JOIN ao.envs e ON e.project_id=s.id
			WHERE s.kind='system' AND ao.runs.id=$2 AND $1::bigint+$3::bigint>0`,
		`WITH m AS (INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT $3, 'user', 'said-in-a-session', a.id FROM ao.actors a WHERE a.name='system' AND $1::bigint+$2::bigint>0 RETURNING id),
			f AS (INSERT INTO ao.artifacts(sha256, file_name, mime, size_bytes) VALUES (repeat('c',64), 'shot.png', 'image/png', 4) RETURNING id)
			INSERT INTO ao.message_attachments(message_id, n, artifact_id, file_name) SELECT m.id, 1, f.id, 'shot.png' FROM m, f`,
	} {
		if _, err := pool.Exec(ctx, q, caller, research, chat); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	status := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, research); err != nil {
			t.Fatal(err)
		}
	}
	status(`UPDATE ao.runs SET status='running', ended_at=NULL WHERE id=$1`)
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err == nil || !strings.Contains(err.Error(), "Research of a session about demo is running") {
		t.Fatalf("a delete while research runs: %v", err)
	}
	status(`UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`)
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT concat_ws(' ', (SELECT count(*) FROM ao.chats WHERE id=$1), (SELECT count(*) FROM ao.artifacts WHERE sha256=repeat('c',64)),
		(SELECT count(*) FROM ao.file_trash WHERE sha256=repeat('c',64)), (SELECT count(*) FROM ao.runs r WHERE r::text LIKE '%said-in-a-session%'), (SELECT count(*) FROM ao.runs WHERE id=$2 AND log_deleted_at IS NOT NULL))`,
		chat, research).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "0 0 1 0 1" {
		t.Fatalf("chats, pictures, queued files, runs with the words, research run marked: %q", got)
	}
}

// A card's research holds up archive and delete from the question to the end of the researcher's run, and delete takes its words, log and tool calls (PAR-170).
func TestACardsResearchHoldsUpArchiveAndDeleteAndGoesWithTheProject(t *testing.T) {
	ctx, pool, by := seeded(t)
	asker, card, err := dbtest.InsertRun(ctx, pool, "asker", "ro", "", 903)
	if err != nil {
		t.Fatal(err)
	}
	research, _, err := dbtest.InsertRun(ctx, pool, fmt.Sprintf("research:%d:c1", asker), "ro", "", 904)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, asker)
	exec(`UPDATE ao.runs SET kind='chat', card_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, goals_version_id=NULL, status='ok', ended_at=now(),
		result='{"summary":"said-in-research"}', project_id=s.id, env_version_id=e.current_version_id FROM ao.projects s JOIN ao.envs e ON e.project_id=s.id
		WHERE s.kind='system' AND ao.runs.id=$1`, research)
	exec(`INSERT INTO ao.log_lines(run_id, seq, kind, text) VALUES ($1,1,'tool','said-in-research')`, research)
	exec(`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, args_redacted) VALUES ($1,'web','search','read',true,'ok','{"q":"said-in-research"}')`, research)
	exec(`INSERT INTO ao.card_research(card_id, run_id, question) VALUES ($1,$2,'what?')`, card, asker)
	refused := func(when string) {
		t.Helper()
		const words = "Research of a card of demo is under way. Wait until it ends"
		if err := provision.Archive(ctx, pool, "demo", by); err == nil || !strings.Contains(err.Error(), words) {
			t.Fatalf("an archive %s: %v", when, err)
		}
		if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err == nil || !strings.Contains(err.Error(), words) {
			t.Fatalf("a delete %s: %v", when, err)
		}
	}
	refused("with a question asked and no researcher yet")
	exec(`UPDATE ao.card_research SET state='running', research_run_id=$1`, research)
	exec(`UPDATE ao.runs SET status='running', ended_at=NULL WHERE id=$1`, research)
	refused("while the researcher runs")
	exec(`UPDATE ao.card_research SET state='failed', closed_at=now()`)
	refused("while a closed question's run is still ending")
	exec(`UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, research)
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT concat_ws(' ', (SELECT count(*) FROM ao.runs r WHERE r::text LIKE '%said-in-research%'), (SELECT count(*) FROM ao.log_lines WHERE run_id=$1),
		(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1), (SELECT count(*) FROM ao.runs WHERE id=$1 AND log_deleted_at IS NOT NULL))`, research).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "0 0 0 1" {
		t.Fatalf("runs with the words, log lines, tool calls, research run marked: %q", got)
	}
}
