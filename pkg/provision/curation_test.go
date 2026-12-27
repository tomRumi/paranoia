package provision_test

import (
	"os"
	"strings"
	"testing"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store/dbtest"
)

// A memory curation run belongs to the system project: while it is live the project it curates is busy, and the project's delete forgets what the run held, which would be open to
// query_db once its session's row is gone.
func TestDeleteForgetsWhatTheCurationRunsHeld(t *testing.T) {
	ctx, pool, by := seeded(t)
	sql, err := os.ReadFile("../../ops/config-export-query-role.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "chat:c1:1", "ro", "", 901)
	if err != nil {
		t.Fatal(err)
	}
	var chat int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, curates_project, curates_step) SELECT a.id, $1, p.id, 'merge' FROM ao.agents a, ao.projects p
		WHERE a.name='deputy-owner' AND p.slug='demo' RETURNING id`, by).Scan(&chat); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE ao.runs SET kind='chat', card_id=NULL, node_id=NULL, stage_key=NULL, workflow_version_id=NULL, chat_id=$2 WHERE id=$1`,
		`UPDATE ao.runs SET project_id=s.id, goals_version_id=NULL, env_version_id=e.current_version_id FROM ao.projects s JOIN ao.envs e ON e.project_id=s.id WHERE s.kind='system' AND ao.runs.id=$1 AND $2::bigint>0`,
		`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, args_redacted, status) SELECT $1, 'deputy_tools', 'submit_memory_pages', 'read', true, '{"answer":"NOTE-TEXT"}', 'ok' WHERE $2::bigint>0`,
		`INSERT INTO ao.log_lines(run_id, seq, text) SELECT $1, 1, 'NOTE-TEXT' WHERE $2::bigint>0`,
	} {
		if _, err := pool.Exec(ctx, q, run, chat); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// seen is what query_db reads of the text
	seen := func() (n int) {
		c, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, `SET ROLE ao_query`); err != nil {
			t.Fatal(err)
		}
		defer c.Exec(ctx, `RESET ROLE`)
		if err := c.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.tool_calls WHERE args_redacted::text LIKE '%NOTE-TEXT%')
			+ (SELECT count(*) FROM ao.log_lines l WHERE l::text LIKE '%NOTE-TEXT%')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := seen(); n != 0 {
		t.Fatalf("before the delete query_db reads %d rows of the run's text", n)
	}
	_, err = provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by)
	if err == nil || !strings.Contains(err.Error(), "live") {
		t.Fatalf("delete beside a live curation run: %v", err)
	}
	if err := provision.Archive(ctx, pool, "demo", by); err == nil || !strings.Contains(err.Error(), "live") {
		t.Fatalf("archive beside a live curation run: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, run); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.tool_calls WHERE run_id=$1) + (SELECT count(*) FROM ao.log_lines WHERE run_id=$1)
		+ (SELECT count(*) FROM ao.chats WHERE id=$2)`, run, chat).Scan(&kept); err != nil || kept != 0 {
		t.Errorf("after the delete %d rows of the run and its session are kept (%v)", kept, err)
	}
}
