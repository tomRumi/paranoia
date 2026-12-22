package render_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Real run 4 (problem 1): at "Approve proposal" the reviewer sent the proposal back because no change existed yet, and the engineer's read-only Propose runs were then told to make it. The step judges a
// PROPOSAL: the change is made at the step after the approval. What each role is told there must agree with what the broker accepts (it holds the grades back while the branch has no change): the reviewer
// judges the proposal and grades nothing, the engineer writes the proposal and makes no change. A step whose gates ask for the diff (Implement, Check result) is told none of this.
func TestAProposalStepIsToldItJudgesAProposalNotAChange(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "render-proposal", "ro", "placeholder", 97)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1`, run)
	plantBranch(t, ctx, pool, run, noChangeBody) // the product writes this at every run's start
	key := placementKey(t, ctx, pool, run)
	ready := func(node string) string {
		pool.Exec(ctx, `UPDATE ao.runs SET node_id=$2, grant_json='{"factory_tools":["submit_result"],"perms":{"fields":{"criteria_grades":"rw"}}}' WHERE id=$1`, run, node) // the grant of a checker: the permission matrix gives criteria_grades rw (the reviewer, the tester)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key, CardUID: "uid-pr"})
		if err != nil {
			t.Fatal(err)
		}
		return string(files["inbox/ready.md"])
	}
	for node, want := range map[string]string{
		"n7": "judges a proposal, not a change",           // the reviewer at Approve proposal
		"n6": "you write the proposal and make no change", // the engineer at Propose
	} {
		got := ready(node)
		if !strings.Contains(got, want) {
			t.Errorf("node %s: ready.md does not say %q:\n%s", node, want, got)
		}
		if strings.Contains(got, contract.GradeLine) { // the broker refuses grades before a change exists (holdGrades): no step of the proposal is told it may grade
			t.Errorf("node %s: ready.md carries the grade line at a step where no change exists:\n%s", node, got)
		}
		if node == "n7" && (!strings.Contains(got, "send back") || !strings.Contains(got, "rade no criteria")) {
			t.Errorf("the reviewer at the proposal is not told what to leave out:\n%s", got)
		}
	}
	plantBranch(t, ctx, pool, run, diffBody) // the build run left a change: the steps after it have one to grade
	for _, node := range []string{"n3", "n8", "n10"} {
		if got := ready(node); node != "n3" && !strings.Contains(got, contract.GradeLine) { // a step with a change to grade keeps the line
			t.Errorf("node %s has a change to grade but ready.md lacks the grade line:\n%s", node, got)
		}
		if got := ready(node); strings.Contains(got, "proposal, not a change") || strings.Contains(got, "make no change") {
			t.Errorf("node %s is not a proposal step but is told it is:\n%s", node, got)
		}
	}
}

const noChangeBody = "The card's branch card/X-1 changes no file against main."
const diffBody = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -0,0 +1 @@\n+hello\n"

// placementKey gives the run the key the engine gives a card run, so the product's records of the card's placement are found by it (evidence.scopeOf); returns it.
func placementKey(t *testing.T, ctx context.Context, pool *pgxpool.Pool, run int64) string {
	t.Helper()
	var key string
	if err := pool.QueryRow(ctx, `UPDATE ao.runs r SET run_key='card:'||c.uid::text||':p'||c.placement_seq||':x' FROM ao.cards c WHERE r.id=$1 AND c.id=r.card_id RETURNING r.run_key`, run).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

// plantBranch writes the product's record of the card's branch against main (kind branch_diff), as the app does at the start of a run; the newest one is the answer.
func plantBranch(t *testing.T, ctx context.Context, pool *pgxpool.Pool, run int64, body string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT card_id, id, 'branch_diff', 'Changed files', $2, (SELECT id FROM ao.actors WHERE name='system') FROM ao.runs WHERE id=$1`, run, body); err != nil {
		t.Fatal(err)
	}
}

// Journey run m (j4 4.3) and its review: the brief and the broker disagreed on whether a checker may grade. ONE rule decides (evidence.AwaitsChange, which the broker refuses by): the workflow expects a
// change and the card's branch shows none. So on EVERY agent step of the seeded workflow the grade line is in ready.md exactly when the broker would take grades, in both states of the branch: at
// Approve proposal with nothing on the branch (a first pass) no grade line; at the same step with a change on it (a card sent back by a bug) the grade line; a checker at a diff step whose record
// shows no change is not told it may grade.
func TestTheGradeLineFollowsTheRuleTheBrokerRefusesBy(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, card, err := dbtest.InsertRun(ctx, pool, "render-gradeline", "ro", "placeholder", 98)
	if err != nil {
		t.Fatal(err)
	}
	key := placementKey(t, ctx, pool, run)
	var raw []byte
	if err := pool.QueryRow(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1) WHERE id=$1 RETURNING (SELECT graph FROM ao.workflow_versions WHERE id=workflow_version_id)`, run).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	g, err := graph.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	line := func(node string) bool {
		pool.Exec(ctx, `UPDATE ao.runs SET node_id=$2, grant_json='{"factory_tools":["submit_result"],"perms":{"fields":{"criteria_grades":"rw"}}}' WHERE id=$1`, run, node)
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key, CardUID: "uid-gl"})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(files["inbox/ready.md"]), contract.GradeLine)
	}
	withheld, given := 0, 0
	for _, body := range []string{noChangeBody, diffBody} { // the newest record is the answer: the second is a change the build run left
		plantBranch(t, ctx, pool, run, body)
		awaits, err := evidence.AwaitsChange(ctx, pool, g, card) // what the broker asks at submit
		if err != nil {
			t.Fatal(err)
		}
		if awaits != (body == noChangeBody) {
			t.Fatalf("AwaitsChange is %v for the record %q", awaits, body)
		}
		for _, n := range g.Nodes {
			if n.Type != graph.Agent {
				continue
			}
			if has := line(n.ID); has == awaits {
				t.Errorf("node %s (%s), record %q: grade line in ready.md is %v, but the broker would take grades=%v", n.ID, n.Cfg.Name, body, has, !awaits)
			}
			if awaits {
				withheld++
			} else {
				given++
			}
		}
	}
	if withheld == 0 || given == 0 {
		t.Errorf("%d briefs withheld the grade line and %d gave it: the test checks nothing", withheld, given)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET node_id='n7' WHERE id=$1`, run)
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key, CardUID: "uid-gl"})
	if err != nil {
		t.Fatal(err)
	}
	if r := string(files["inbox/ready.md"]); !strings.Contains(r, "judges a proposal, not a change") || strings.Contains(r, "rade no criteria") {
		t.Errorf("at Approve proposal with a change on the branch the proposal wording stays but the grading ban goes:\n%s", r)
	}
}

// A resumed wake is told not to read ready.md again, so its delta carries the right to grade as the rest of the step's rules: a reviewer who first woke at Approve proposal (no change) and resumes
// at a step with a change is told it may grade; at a step with no change it is told to send no criteria.
func TestAResumedWakeIsToldWhetherItMayGrade(t *testing.T) {
	ctx, pool := resumedCard(t, "dg", 308)
	var run, card int64
	pool.QueryRow(ctx, `SELECT id, card_id FROM ao.runs WHERE run_key='dg-now'`).Scan(&run, &card)
	pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id='n10', grant_json='{"factory_tools":["submit_result"],"perms":{"fields":{"criteria_grades":"rw"}}}' WHERE id=$1`, run)
	pool.Exec(ctx, `UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$2)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$2)||':y' WHERE id=$1`, run, card)
	var key string
	pool.QueryRow(ctx, `SELECT run_key FROM ao.runs WHERE id=$1`, run).Scan(&key)
	addHistory(t, ctx, pool, key, "comment", "card.comment", "A-COMMENT", "1 hour")
	plantBranch(t, ctx, pool, run, diffBody)
	if d := string(wake(t, ctx, pool, key, "deliver")["inbox/delta.md"]); !strings.Contains(d, contract.GradeLine) {
		t.Errorf("the delta of a resumed checker at a step with a change lacks the grade line:\n%s", d)
	}
	plantBranch(t, ctx, pool, run, noChangeBody)
	if d := string(wake(t, ctx, pool, key, "deliver")["inbox/delta.md"]); strings.Contains(d, contract.GradeLine) || !strings.Contains(d, "send your verdict and no criteria") {
		t.Errorf("the delta of a resumed checker with no change on the branch must say no criteria:\n%s", d)
	}
}

// Real run 4 (problem 6): a criterion that names main cannot pass before Publish, and an engineer asked the owner whether to merge into main itself. Every run of a project that keeps its work in git
// is told, in ready.md and in the delta of a resumed wake, that criteria are judged on the card's branch and that Publish merges it.
func TestAGitRunIsToldCriteriaAreJudgedOnTheCardsBranchAndPublishMerges(t *testing.T) {
	ctx, pool := resumedCard(t, "db", 307)
	branch := func(project, cardKey string) string { return "card/" + cardKey }
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool, CardBranch: branch}, contract.WakeSpec{RunKey: "db-now", Verb: "deliver"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"inbox/ready.md", "inbox/delta.md"} {
		s := string(files[f])
		for _, want := range []string{"judged on the card's branch", "Publish", "never merge"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s of a git project lacks %q:\n%s", f, want, s)
			}
		}
	}
}
