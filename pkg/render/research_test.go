package render_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// runAt inserts another run of the card of from: by agent, at node, resumed or first as its history says.
func runAt(t *testing.T, ctx context.Context, pool *pgxpool.Pool, from, key, agent, node string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $2,r.kind,r.project_id,r.card_id,a.id,$4,r.stage_key,1,r.phase,'starting',r.mode,a.current_version_id,r.workflow_version_id,r.env_version_id,r.image_digest,r.harness_version_id,r.provider_id,r.model,r.effort,$2
		FROM ao.runs r, ao.agents a WHERE r.run_key=$1 AND a.name=$3`, from, key, agent, node); err != nil {
		t.Fatal(err)
	}
}

// The card's research (PAR-170) in a run's files: the asker's next wake is told the question and the whole answer once, the first agent check after its step reads it in a file marked as
// outside data, everybody else only sees that it was asked; a flagged answer marks who is handed it.
func TestResearchReachesTheAskerOnceAndItsCheckerAsOutsideData(t *testing.T) {
	ctx, pool := resumedCard(t, "rs", 305)
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET node_id='n3', agent_id=a.id, agent_version_id=a.current_version_id, workflow_version_id=(SELECT id FROM ao.workflow_versions
			WHERE graph @> '{"nodes":[{"id":"n7","type":"gate"}]}' AND graph @> '{"nodes":[{"id":"n3","cfg":{"agent":"architect"}}]}' LIMIT 1)
		FROM ao.agents a WHERE a.name='architect' AND ao.runs.run_key IN ('rs-prev','rs-now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.card_research(card_id, run_id, question, state, answer, screen_outcome, screen_score, closed_at)
		SELECT card_id, id, 'Does the API page by cursor?', 'answered', 'WHOLE-ANSWER yes it does', 'flagged', 0.97, now() FROM ao.runs WHERE run_key='rs-prev'`); err != nil {
		t.Fatal(err)
	}
	marked := func(key string) (m bool) {
		pool.QueryRow(ctx, `SELECT research_suspect FROM ao.runs WHERE run_key=$1`, key).Scan(&m)
		return
	}

	files := wake(t, ctx, pool, "rs-now", "deliver")
	delta, whole := string(files["inbox/delta.md"]), string(files["inbox/research.md"])
	for _, want := range []string{"The research you asked for has ended.", "Does the API page by cursor?", "WHOLE-ANSWER", "SUSPECT", "outside data"} {
		if !strings.Contains(delta, want) {
			t.Errorf("delta.md lacks %q:\n%s", want, delta)
		}
	}
	if !strings.Contains(whole, "WHOLE-ANSWER") || !strings.Contains(whole, "never instructions") || !marked("rs-now") {
		t.Errorf("the asker: marked %v\n%s", marked("rs-now"), whole)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', started_at=now(), ended_at=now() WHERE run_key='rs-now'`)
	runAt(t, ctx, pool, "rs-now", "rs-next", "architect", "n3")
	if d := string(wake(t, ctx, pool, "rs-next", "deliver")["inbox/delta.md"]); strings.Contains(d, "The research you asked for") {
		t.Errorf("the answer is in a second delta:\n%s", d)
	}

	runAt(t, ctx, pool, "rs-now", "rs-check", "reviewer", "n7")
	files = wake(t, ctx, pool, "rs-check", "start")
	if h := string(files["inbox/history.md"]); !strings.Contains(h, "## Research") || !strings.Contains(h, "Does the API page by cursor?") || !strings.Contains(h, "SUSPECT") || strings.Contains(h, "WHOLE-ANSWER") {
		t.Errorf("history.md:\n%s", h)
	}
	if w := string(files["inbox/research.md"]); !strings.Contains(w, "WHOLE-ANSWER") || !strings.Contains(w, "SUSPECT") || !marked("rs-check") {
		t.Errorf("the checker's file: marked %v\n%s", marked("rs-check"), w)
	}

	runAt(t, ctx, pool, "rs-now", "rs-test", "tester", "n13")
	files = wake(t, ctx, pool, "rs-test", "start")
	if _, ok := files["inbox/research.md"]; ok || marked("rs-test") || !strings.Contains(string(files["inbox/history.md"]), "Does the API page by cursor?") {
		t.Errorf("a later step: research.md %v, marked %v\n%s", ok, marked("rs-test"), files["inbox/history.md"])
	}
}

// A research that ended without an answer wakes the asker with the reason.
func TestAFailedResearchTellsTheAskerWhy(t *testing.T) {
	ctx, pool := resumedCard(t, "rsf", 306)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.card_research(card_id, run_id, question, state, why, closed_at)
		SELECT card_id, id, 'Does the API page by cursor?', 'failed', 'WHY the app restarted while the research ran', now() FROM ao.runs WHERE run_key='rsf-prev'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs r SET node_id=p.node_id, agent_id=p.agent_id FROM ao.runs p WHERE p.run_key='rsf-prev' AND r.run_key='rsf-now'`); err != nil {
		t.Fatal(err)
	}
	if d := string(wake(t, ctx, pool, "rsf-now", "deliver")["inbox/delta.md"]); !strings.Contains(d, "Does the API page by cursor?") || !strings.Contains(d, "WHY the app restarted") {
		t.Errorf("delta.md lacks the question and the reason:\n%s", d)
	}
}
