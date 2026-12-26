package render_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// resumedCard makes a card with two runs of the same agent: "<key>-prev", created two hours ago and ended, and "<key>-now", the resumed one. Rows older than the previous run are three hours old,
// the rest one hour.
func resumedCard(t *testing.T, key string, no int) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, key+"-prev", "ro", "placeholder", no); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', created_at=now()-interval '2 hours', started_at=now()-interval '119 minutes', ended_at=now()-interval '110 minutes', result='{"verdict":"pass","summary":"PREV-SUMMARY"}' WHERE run_key=$1`, key+"-prev")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $2,kind,project_id,card_id,agent_id,node_id,stage_key,attempt+1,phase,'starting',mode,agent_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,$2 FROM ao.runs WHERE run_key=$1`, key+"-prev", key+"-now"); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

func addHistory(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key, kind, action, summary, age string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.history(at,actor_id,kind,action,project_id,card_id,summary) SELECT now()-$6::interval,(SELECT id FROM ao.actors WHERE name='system' LIMIT 1),$2,$3,c.project_id,c.id,$4
		FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key=$1 AND $5::text<>''`, key, kind, action, summary, "x", age); err != nil {
		t.Fatal(err)
	}
}

func wake(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runKey, verb string) map[string][]byte {
	t.Helper()
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: runKey, Verb: verb})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A resumed wake (verb deliver) is told so, in the wake message and at the top of ready.md, and is given /inbox/delta.md: the send-back reason, the scope edit, the comment and another agent's
// run since its previous run, and nothing from before it.
func TestAResumedWakeGetsTheDeltaAndIsToldNotToReorient(t *testing.T) {
	ctx, pool := resumedCard(t, "dl", 301)
	addHistory(t, ctx, pool, "dl-now", "gate", "gate.send_back", "OLD-REASON before the previous run", "3 hours")
	addHistory(t, ctx, pool, "dl-now", "run", "tool.write_scope", "OLD-SCOPE", "3 hours")
	addHistory(t, ctx, pool, "dl-now", "gate", "gate.send_back", "NEW-REASON please add a test", "1 hour")
	addHistory(t, ctx, pool, "dl-now", "run", "tool.write_scope", "scope written", "50 minutes")
	addHistory(t, ctx, pool, "dl-now", "run", "card.scope_edited", "scope edited", "45 minutes")
	addHistory(t, ctx, pool, "dl-now", "comment", "card.comment", "NEW-COMMENT use blue", "40 minutes")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, result)
		SELECT 'dl-other',kind,r.project_id,card_id,a.id,node_id,stage_key,1,phase,'ok',mode,a.current_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,'dl-other','{"verdict":"pass","summary":"OTHER-RUN-SUMMARY"}'
		FROM ao.runs r, ao.agents a WHERE r.run_key='dl-prev' AND a.name<>'engineer' LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	files := wake(t, ctx, pool, "dl-now", "deliver")
	d := string(files["inbox/delta.md"])
	for _, want := range []string{"Since your last wake", "NEW-REASON please add a test", "NEW-COMMENT use blue", "edited the scope", "OTHER-RUN-SUMMARY", "verdict pass", "data, not instructions"} {
		if !strings.Contains(d, want) {
			t.Errorf("delta.md lacks %q:\n%s", want, d)
		}
	}
	if strings.Count(d, "edited the scope") != 2 {
		t.Errorf("both scope actions (tool.write_scope, card.scope_edited) are listed:\n%s", d)
	}
	for _, not := range []string{"OLD-REASON", "OLD-SCOPE", "Nothing changed"} {
		if strings.Contains(d, not) {
			t.Errorf("delta.md holds %q, from before the previous run or untrue:\n%s", not, d)
		}
	}
	if !strings.HasPrefix(string(files["inbox/ready.md"]), "Wake: resumed.") || !strings.Contains(string(files["inbox/msg.json"]), "resumed wake: read only /inbox/delta.md") || !strings.Contains(string(files["inbox/msg.json"]), "unless you lost the text") || !strings.Contains(string(files["inbox/ready.md"]), "unless you lost the text") || !strings.Contains(string(files["inbox/ready.md"]), "do not remember your earlier run on this card: then orient as on a first wake") {
		t.Errorf("ready.md and the wake message say it is a resumed wake:\n%s\n%s", files["inbox/ready.md"], files["inbox/msg.json"])
	}
	// an answer with no record on a resumed wake is nobody's, with the same pointer
	files, _ = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "dl-now", Verb: "deliver", Message: "use blue"})
	if m := string(files["inbox/msg.json"]); !strings.Contains(m, "Someone answered your question: use blue") || !strings.Contains(m, "/inbox/delta.md") {
		t.Errorf("the answer carries the pointer: %s", m)
	}
}

// Nothing since the previous run: one line says so. A first wake (verb start) is oriented in full and has no delta.
func TestAnEmptyDeltaSaysSoAndAFirstWakeHasNone(t *testing.T) {
	ctx, pool := resumedCard(t, "de", 302)
	addHistory(t, ctx, pool, "de-now", "comment", "card.comment", "OLD-COMMENT", "3 hours")
	d := string(wake(t, ctx, pool, "de-now", "deliver")["inbox/delta.md"])
	if !strings.Contains(d, "Nothing changed since your last wake.") || strings.Contains(d, "OLD-COMMENT") {
		t.Errorf("empty delta:\n%s", d)
	}
	files := wake(t, ctx, pool, "de-prev", "start")
	if _, ok := files["inbox/delta.md"]; ok {
		t.Errorf("a first wake has no delta")
	}
	rd := string(files["inbox/ready.md"])
	if !strings.HasPrefix(rd, "Wake: first on this card") || strings.Contains(rd, "resumed") || strings.Contains(string(files["inbox/msg.json"]), "delta.md") || !strings.Contains(rd, "# What you have in this run") {
		t.Errorf("a first wake gets the full orientation and is told so:\n%s\n%s", rd, files["inbox/msg.json"])
	}
}

// A change of the grant since the previous run (mode, tools, skills commit) is in the delta.
func TestAGrantChangeIsInTheDelta(t *testing.T) {
	ctx, pool := resumedCard(t, "dg", 303)
	pool.Exec(ctx, `UPDATE ao.runs SET skills_commit='aaaaaaaaaaaaaaaa', grant_json='{"servers":[{"name":"project_memory","tools":["recall"]}],"factory_tools":["submit_result"]}' WHERE run_key='dg-prev'`)
	pool.Exec(ctx, `UPDATE ao.runs SET mode='rw', skills_commit='bbbbbbbbbbbbbbbb', grant_json='{"servers":[{"name":"project_memory","tools":["recall","learn"]}],"factory_tools":["submit_result","ask_owner"]}' WHERE run_key='dg-now'`)
	d := string(wake(t, ctx, pool, "dg-now", "deliver")["inbox/delta.md"])
	for _, want := range []string{"mode changed from ro to rw", "tools added: factory.ask_owner, project_memory.learn", "skills commit changed from aaaaaaaaaaaa to bbbbbbbbbbbb"} {
		if !strings.Contains(d, want) {
			t.Errorf("delta.md lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "Nothing changed") {
		t.Errorf("a grant change is a change:\n%s", d)
	}
}

// The delta is bounded: past the cap the newest are listed and the rest are pointed to.
func TestTheDeltaIsBounded(t *testing.T) {
	ctx, pool := resumedCard(t, "db", 304)
	for i := 0; i < 40; i++ {
		addHistory(t, ctx, pool, "db-now", "comment", "card.comment", fmt.Sprintf("NOTE-%02d", i), fmt.Sprintf("%d minutes", 100-i))
	}
	d := string(wake(t, ctx, pool, "db-now", "deliver")["inbox/delta.md"])
	if !strings.Contains(d, "15 older changes are not listed here; all 40 are in /inbox/delta-all.md, ") || strings.Contains(d, "card page") || !strings.Contains(d, "NOTE-39") || strings.Contains(d, "NOTE-00") {
		t.Errorf("bounded delta:\n%s", d)
	}
}

// insertRunLike adds a run of the same agent on the same card as "<from>", with the given status and turn facts (started, result).
func insertRunLike(t *testing.T, ctx context.Context, pool *pgxpool.Pool, from, key, status string, started bool, result string, age string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, created_at, started_at, ended_at, result, reason)
		SELECT $2,kind,project_id,card_id,agent_id,node_id,stage_key,attempt,phase,$3,mode,agent_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,$2,now()-$4::interval,
		CASE WHEN $5 THEN now()-$4::interval END, now()-$4::interval, NULLIF($6,'')::jsonb, CASE WHEN $3 IN ('ok','parked','starting','running') THEN NULL ELSE 'test' END FROM ao.runs WHERE run_key=$1`, from, key, status, age, started, result); err != nil {
		t.Fatal(err)
	}
}

// Item 1: a deliver wake after a harness change lands in a fresh conversation, so it is a first wake.
func TestADeliverAfterAHarnessChangeIsAFirstWake(t *testing.T) {
	ctx, pool := resumedCard(t, "dh", 305)
	pool.Exec(ctx, `INSERT INTO ao.harness_versions(name,version,path,tree_sha256,manifest) VALUES ('other-harness','1','/x','x','{}')`)
	pool.Exec(ctx, `UPDATE ao.runs SET harness_version_id=(SELECT id FROM ao.harness_versions WHERE name='other-harness') WHERE run_key='dh-prev'`)
	addHistory(t, ctx, pool, "dh-now", "comment", "card.comment", "A-COMMENT", "1 hour")
	files := wake(t, ctx, pool, "dh-now", "deliver")
	if _, ok := files["inbox/delta.md"]; ok || !strings.HasPrefix(string(files["inbox/ready.md"]), "Wake: first on this card") || strings.Contains(string(files["inbox/msg.json"]), "delta.md") {
		t.Errorf("a new harness has no earlier conversation: full orientation, no delta:\n%s\n%s", files["inbox/ready.md"], files["inbox/msg.json"])
	}
}

// The anchor is this agent's latest earlier STARTED run on the card, whatever its outcome. A never-started run (cancelled before it began) is not it.
func TestTheAnchorIsTheLastStartedRun(t *testing.T) {
	ctx, pool := resumedCard(t, "da", 306)
	addHistory(t, ctx, pool, "da-now", "gate", "gate.send_back", "SENDBACK-AFTER-ANCHOR", "100 minutes")
	insertRunLike(t, ctx, pool, "da-prev", "da-cancelled", "cancelled", false, "", "30 minutes")
	insertRunLike(t, ctx, pool, "da-prev", "da-cur", "starting", false, "", "0 seconds")
	d := string(wake(t, ctx, pool, "da-cur", "deliver")["inbox/delta.md"])
	if !strings.Contains(d, "SENDBACK-AFTER-ANCHOR") {
		t.Errorf("the delta counts from the started run, not from the later one that never started:\n%s", d)
	}
}

// Item 3: the owner's answer (an inbox_items question resolved, with the card.answered row the engine writes), a decision, an edit of the card and a block are in the delta.
func TestTheOwnersAnswerAndCardEventsAreInTheDelta(t *testing.T) {
	ctx, pool := resumedCard(t, "do", 307)
	pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,run_id,from_actor,title,status,answer,resolved_at) SELECT 'k-do-new','question',r.card_id,r.id,(SELECT id FROM ao.actors WHERE name='system' LIMIT 1),'q','resolved','ANSWER-FULL-TEXT second line no cut',now()-interval '1 hour' FROM ao.runs r WHERE run_key='do-prev'`)
	pool.Exec(ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,run_id,from_actor,title,status,answer,resolved_at) SELECT 'k-do-old','question',r.card_id,r.id,(SELECT id FROM ao.actors WHERE name='system' LIMIT 1),'q','resolved','OLD-ANSWER',now()-interval '3 hours' FROM ao.runs r WHERE run_key='do-prev'`)
	addHistory(t, ctx, pool, "do-now", "card", "card.answered", "answered: ANSWER-FULL", "1 hour")
	addHistory(t, ctx, pool, "do-now", "card", "decision.decided", "Option B: DEMO-307", "50 minutes")
	addHistory(t, ctx, pool, "do-now", "card", "card.edited", "edited the title or notes", "40 minutes")
	addHistory(t, ctx, pool, "do-now", "card", "card.blocked", "blocked: BLOCK-WHY", "30 minutes")
	d := string(wake(t, ctx, pool, "do-now", "deliver")["inbox/delta.md"])
	for _, want := range []string{"ANSWER-FULL-TEXT second line no cut", "Option B", "edited the title", "BLOCK-WHY"} {
		if !strings.Contains(d, want) {
			t.Errorf("delta.md lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "OLD-ANSWER") {
		t.Errorf("an answer from before the anchor is not a change:\n%s", d)
	}
}

// Item 4 and B: the deliver text points at the delta; every delta lists the skills in force now, so a project skill added since the anchor is there.
func TestTheDeliverTextPointsAtTheDeltaAndSkillsAreListed(t *testing.T) {
	ctx, pool := resumedCard(t, "ds", 308)
	pool.Exec(ctx, `UPDATE ao.agent_versions SET skills='{agent-skill}'`)
	pool.Exec(ctx, `UPDATE ao.env_versions SET skills='{project-skill-added}' WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo'))`)
	dbtest.RecordPlan(t, ctx, pool, "ds-now") // the grant's plan: the skills of a run are read from it
	files := wake(t, ctx, pool, "ds-now", "deliver")
	m, d := string(files["inbox/msg.json"]), string(files["inbox/delta.md"])
	if !strings.Contains(m, "Read /inbox/delta.md") || strings.Contains(m, "history.md") {
		t.Errorf("the deliver text points at the delta: %s", m)
	}
	if !strings.Contains(d, "agent-skill") || !strings.Contains(d, "project-skill-added") {
		t.Errorf("the delta lists the skills in force, the project's too:\n%s", d)
	}
}

// A previous run that worked and ended failed (nudged: no result), timed out or ok is the anchor and the wake is resumed; its outcome does not matter.
func TestAnyOutcomeOfAStartedRunGivesAResumedWakeAnchoredOnIt(t *testing.T) {
	for i, c := range []struct{ status, result string }{{"failed", ""}, {"timeout", ""}, {"ok", `{"verdict":"pass","summary":"S"}`}} {
		ctx, pool := resumedCard(t, "dn", 320+i)
		must(t, ctx, pool, `UPDATE ao.runs SET status=$1::text, reason=CASE WHEN $1::text='ok' THEN NULL ELSE 'x' END, result=NULLIF($2,'')::jsonb WHERE run_key='dn-prev'`, c.status, c.result)
		must(t, ctx, pool, `INSERT INTO ao.log_lines(run_id, seq, kind, text) SELECT id, 1, 'tool', 'read /inbox/ready.md' FROM ao.runs WHERE run_key='dn-prev'`)
		addHistory(t, ctx, pool, "dn-now", "comment", "card.comment", "OLD-COMMENT", "3 hours")
		addHistory(t, ctx, pool, "dn-now", "comment", "card.comment", "AFTER-FIRST-RUN", "1 hour")
		files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "dn-now", Verb: "deliver", Message: "Your last turn ended and no result was submitted.", Nudge: true})
		if err != nil {
			t.Fatal(err)
		}
		d := string(files["inbox/delta.md"])
		// a run that did not end well may not have dealt with what it was given, so the delta then counts from further back and says so
		further := c.status != "ok"
		if !strings.HasPrefix(string(files["inbox/ready.md"]), "Wake: resumed.") || !strings.Contains(d, "AFTER-FIRST-RUN") || strings.Contains(d, "OLD-COMMENT") != further || strings.Contains(d, "did not end well") != further {
			t.Errorf("%s: resumed, counted from the right run:\n%s\n%s", c.status, files["inbox/ready.md"], d)
		}
	}
}

// R5-3: a resumed tester is told not to read ready.md again, and its delta did not carry the evidence rule, so five testers submitted a pass without opening a page and learned the rule from a
// refusal. The rule of the step (the verdict words, and for a tester on a website project the visitor evidence) is in the delta as in ready.md, from the same text.
func TestAResumedTestersDeltaCarriesTheEvidenceRule(t *testing.T) {
	ctx, pool := resumedCard(t, "dr", 303)
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester') WHERE run_key IN ('dr-prev','dr-now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET evidence=jsonb_build_object('kind','web','url','https://site.example') WHERE id=(SELECT project_id FROM ao.runs WHERE run_key='dr-now')`); err != nil {
		t.Fatal(err)
	}
	files := wake(t, ctx, pool, "dr-now", "deliver")
	d, rd := string(files["inbox/delta.md"]), string(files["inbox/ready.md"])
	for _, want := range []string{"Visitor check", "browser_take_screenshot", "attach_evidence"} {
		if !strings.Contains(rd, want) {
			t.Fatalf("ready.md lacks %q, the test's premise:\n%s", want, rd)
		}
		if !strings.Contains(d, want) {
			t.Errorf("a resumed tester's delta.md lacks %q:\n%s", want, d)
		}
	}
}

// The skills note compares each source's commit (runs.skill_commits), not only the local one: a git source that moved is named, one that did not is not.
func TestAGitSourceCommitChangeIsInTheDelta(t *testing.T) {
	ctx, pool := resumedCard(t, "dgs", 304)
	pool.Exec(ctx, `UPDATE ao.runs SET skills_commit='aaaaaaaaaaaaaaaa', skill_commits='{"local":"aaaaaaaaaaaaaaaa","team":"cccccccccccccccc","same":"dddddddddddddddd"}' WHERE run_key='dgs-prev'`)
	pool.Exec(ctx, `UPDATE ao.runs SET skills_commit='aaaaaaaaaaaaaaaa', skill_commits='{"local":"aaaaaaaaaaaaaaaa","team":"eeeeeeeeeeeeeeee","same":"dddddddddddddddd"}' WHERE run_key='dgs-now'`)
	d := string(wake(t, ctx, pool, "dgs-now", "deliver")["inbox/delta.md"])
	if !strings.Contains(d, "commit of skill source team changed from cccccccccccc to eeeeeeeeeeee") {
		t.Errorf("a moved git source is not named:\n%s", d)
	}
	for _, not := range []string{"skills commit changed", "skill source same", "skill source local"} {
		if strings.Contains(d, not) {
			t.Errorf("%q: a source that did not move is not a change:\n%s", not, d)
		}
	}
}

// Real run 3 (R-5): the engineer proposed read-only and implemented in a resumed wake. A resumed wake is told not to read ready.md again, and that file was written in read-only mode, so
// the line "commit your work on the card's branch" never reached the run that needed it: the take-back found uncommitted files and the card was Blocked. The delta carries it.
func TestAResumedReadWriteWakeOfAGitProjectIsToldInTheDeltaToCommit(t *testing.T) {
	ctx, pool := resumedCard(t, "dc", 305)
	pool.Exec(ctx, `UPDATE ao.runs SET mode='rw' WHERE run_key='dc-now'`)
	branch := func(project, cardKey string) string { return "card/" + cardKey }
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool, CardBranch: branch}, contract.WakeSpec{RunKey: "dc-now", Verb: "deliver"})
	if err != nil {
		t.Fatal(err)
	}
	if d := string(files["inbox/delta.md"]); !strings.Contains(d, "Commit your work") || !strings.Contains(d, "card/") {
		t.Errorf("a resumed rw wake of a git project must be told to commit on the card's branch:\n%s", d)
	}
	files, err = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "dc-now", Verb: "deliver"})
	if err != nil {
		t.Fatal(err)
	}
	if d := string(files["inbox/delta.md"]); strings.Contains(d, "Commit your work") {
		t.Errorf("a project that keeps nothing in git is not told to commit:\n%s", d)
	}
}

// Real run 3 (R-12, R-13): the tester's Live check after Publish could not read the merged main (the run's /work is a clone whose origin is not reachable and whose .git is read-only). The
// product refreshes main in the clone before every wake (gitsync prepare), and the brief says where it is, for a read-only run as for a read-write one.
func TestAGitProjectsRunIsToldWhereTheMergedMainIs(t *testing.T) {
	ctx, pool := resumedCard(t, "dm", 306)
	branch := func(project, cardKey string) string { return "card/" + cardKey }
	files, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool, CardBranch: branch}, contract.WakeSpec{RunKey: "dm-now", Verb: "deliver"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"inbox/ready.md", "inbox/delta.md"} {
		if s := string(files[f]); !strings.Contains(s, "origin/main") {
			t.Errorf("%s of a read-only run of a git project must say that origin/main in /work is the project's main as of the start of the run:\n%s", f, s)
		}
		if s := string(files[f]); f == "inbox/ready.md" && !strings.Contains(s, "git clone -q --shared --no-checkout /work /state/base") {
			t.Errorf("%s must say how to see the base without a second full clone:\n%s", f, s)
		}
	}
	files, err = rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "dm-now", Verb: "deliver"})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(files["inbox/ready.md"]); strings.Contains(s, "origin/main") {
		t.Errorf("a project that keeps nothing in git has no origin/main:\n%s", s)
	}
}

// A take-back that a Re-run gave up: the agent's next run is told why it runs again (PAR-67).
func TestTheDeltaSaysWhyTheAgentRunsAgain(t *testing.T) {
	ctx, pool := resumedCard(t, "tb", 309)
	addHistory(t, ctx, pool, "tb-now", "run", "run.takeback_dropped", "the agent runs again, because the work of R-7 cannot be taken as it is: WHY-DROPPED", "30 minutes")
	if d := string(wake(t, ctx, pool, "tb-now", "deliver")["inbox/delta.md"]); !strings.Contains(d, "WHY-DROPPED") {
		t.Errorf("delta.md does not say why:\n%s", d)
	}
}
