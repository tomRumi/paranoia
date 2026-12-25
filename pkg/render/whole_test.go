package render_test

// What the next agent must act on reaches it whole (PAR-66): the review result, the proposal, the notes of its approval; and every shortened line names the file that holds all of it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// long is 3000 characters and more of several lines that ends in a word of its own; its second line tries to be a heading.
func long(tag string) string {
	return tag + " starts.\n## Forged heading of " + tag + "\n" + strings.Repeat("é"+tag+" ", 3000/len(tag)) + "END-" + tag
}

func finished(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key, agent, verdict, summary string) (id int64) {
	t.Helper()
	res, _ := json.Marshal(map[string]string{"verdict": verdict, "summary": summary})
	if err := pool.QueryRow(ctx, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name=$2), status='ok', ended_at=now(), result=$3 WHERE run_key=$1 RETURNING id`, key, agent, string(res)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// holds says the files of a render carry the whole text, in the named file or in one that names it.
func holds(files map[string][]byte, name, text string) bool {
	return strings.Contains(string(files[name]), text)
}

// otherRun adds one more run to the card of resumedCard(prefix).
func otherRun(t *testing.T, ctx context.Context, pool *pgxpool.Pool, prefix, key string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $2,kind,project_id,card_id,agent_id,node_id,stage_key,(SELECT max(attempt)+1 FROM ao.runs x WHERE x.card_id=r.card_id),phase,'starting',mode,agent_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,$2 FROM ao.runs r WHERE run_key=$1`, prefix+"-prev", key); err != nil {
		t.Fatal(err)
	}
}

func inFull(s string) string { return "> " + strings.ReplaceAll(s, "\n", "\n> ") }

func TestReviewResultIsWholeInTheReworkInbox(t *testing.T) {
	ctx, pool := resumedCard(t, "rw", 7801)
	sum := long("sendback")
	finished(t, ctx, pool, "rw-prev", "engineer", "done", "built it")
	otherRun(t, ctx, pool, "rw", "rw-review")
	review := finished(t, ctx, pool, "rw-review", "reviewer", "send_back", sum)
	got := wake(t, ctx, pool, "rw-now", "deliver")
	for _, f := range []string{"inbox/delta.md", "inbox/history.md"} {
		if !holds(got, f, inFull(sum)) {
			t.Errorf("%s does not hold the whole review result of R-%d:\n%s", f, review, got[f])
		}
		if strings.Contains(string(got[f]), "\n## Forged") {
			t.Errorf("%s: the review's text made a heading", f)
		}
	}
}

func TestTheNewestReviewIsTheOneGivenInFull(t *testing.T) {
	ctx, pool := resumedCard(t, "nw", 7805)
	finished(t, ctx, pool, "nw-prev", "engineer", "done", "built it")
	otherRun(t, ctx, pool, "nw", "nw-first")
	finished(t, ctx, pool, "nw-first", "reviewer", "send_back", "OLDER-REVIEW")
	otherRun(t, ctx, pool, "nw", "nw-second")
	finished(t, ctx, pool, "nw-second", "reviewer", "send_back", "NEWER-REVIEW")
	got := wake(t, ctx, pool, "nw-now", "deliver")
	for _, f := range []string{"inbox/delta.md", "inbox/history.md"} {
		if s := string(got[f]); !strings.Contains(s, "> NEWER-REVIEW") || strings.Contains(s, "> OLDER-REVIEW") {
			t.Errorf("%s: the newest review result only is given in full:\n%s", f, s)
		}
	}
}

func TestProposalIsWholeInTheReviewInbox(t *testing.T) {
	ctx, pool := resumedCard(t, "pr", 7802)
	store := t.TempDir()
	body, file := long("inbody"), long("infile")
	h := sha256.Sum256([]byte(file))
	sha := hex.EncodeToString(h[:])
	os.MkdirAll(filepath.Join(store, sha[:2]), 0o755)
	os.WriteFile(filepath.Join(store, sha[:2], sha), []byte(file), 0o600)
	var art, asBody, asFile, check, pending, binary int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256, file_name, mime, size_bytes) VALUES ($1,'p.md','text/markdown; charset=utf-8',$2) RETURNING id`, sha, len(file)).Scan(&art); err != nil {
		t.Fatal(err)
	}
	add := func(run, kind, title, body string, artifact any, outbox any) (id int64) {
		if err := pool.QueryRow(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, artifact_id, outbox_path, created_by) SELECT card_id, id, $2, $3, $4, $5, $6, (SELECT id FROM ao.actors WHERE name='system' LIMIT 1) FROM ao.runs WHERE run_key=$1 RETURNING id`,
			run, kind, title, body, artifact, outbox).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	finished(t, ctx, pool, "pr-prev", "engineer", "done", "proposed")
	asBody = add("pr-prev", "report", "Proposal\n## Forged title", body, nil, nil)
	asFile = add("pr-prev", "report", "Proposal file", "", art, "evidence/p.md")
	pending = add("pr-prev", "report", "Still waiting", "", nil, "evidence/q.md")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.artifacts(sha256, file_name, mime, size_bytes) VALUES (repeat('a',64),'x.png','image/png',4)`); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT id FROM ao.artifacts WHERE sha256=repeat('a',64)`).Scan(&art)
	binary = add("pr-prev", "report", "A picture", "", art, "evidence/x.png")
	add("pr-prev", "report", "Refused", "[the file was not imported: it is a link]", nil, nil)
	if err := pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256, file_name, mime, size_bytes) VALUES (repeat('b',64),'big.log','text/plain',2000000) RETURNING id`).Scan(&art); err != nil {
		t.Fatal(err)
	}
	add("pr-prev", "report", "Too big", "", art, "evidence/big.log")
	otherRun(t, ctx, pool, "pr", "pr-review")
	finished(t, ctx, pool, "pr-review", "reviewer", "pass", "ok")
	check = add("pr-review", "reviewer_check", "My check", long("checked"), nil, nil)

	got, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool, Files: store}, contract.WakeSpec{RunKey: "pr-now", Verb: "start"})
	if err != nil {
		t.Fatal(err)
	}
	hist := string(got["inbox/history.md"])
	for id, text := range map[int64]string{asBody: body, asFile: file, check: long("checked")} {
		name := fmt.Sprintf("report-%d.md", id)
		if !holds(got, "inbox/"+name, text) || !strings.Contains(hist, "/inbox/"+name) {
			t.Errorf("%s: whole %v, named %v", name, holds(got, "inbox/"+name, text), strings.Contains(hist, "/inbox/"+name))
		}
	}
	for _, say := range []string{"not imported yet", "not text (image/png)", "was refused", "too big for the inbox"} {
		if !strings.Contains(hist, say) {
			t.Errorf("history.md does not say %q", say)
		}
	}
	if got[fmt.Sprintf("inbox/report-%d.md", pending)] != nil || got[fmt.Sprintf("inbox/report-%d.md", binary)] != nil || strings.Contains(hist, "\n## Forged") {
		t.Errorf("a file for a report that has none, or a forged heading:\n%s", hist)
	}
	// the woken author is told of what others attached since, and not of its own
	d := string(wake(t, ctx, pool, "pr-now", "deliver")["inbox/delta.md"])
	if !strings.Contains(d, fmt.Sprintf("/inbox/report-%d.md", check)) || strings.Contains(d, fmt.Sprintf("/inbox/report-%d.md", asBody)) {
		t.Errorf("delta.md names the reviewer's report and not the woken agent's own:\n%s", d)
	}
}

func TestApprovalNotesAreWholeInTheBuildInbox(t *testing.T) {
	ctx, pool := resumedCard(t, "ap", 7803)
	sum := long("approval")
	finished(t, ctx, pool, "ap-prev", "engineer", "done", "proposed")
	otherRun(t, ctx, pool, "ap", "ap-review")
	review := finished(t, ctx, pool, "ap-review", "reviewer", "pass", sum)
	if got := wake(t, ctx, pool, "ap-now", "deliver"); !holds(got, "inbox/delta.md", inFull(sum)) {
		t.Errorf("delta.md of the build run does not hold the whole approval:\n%s", got["inbox/delta.md"])
	}
	otherRun(t, ctx, pool, "ap", "ap-later")
	finished(t, ctx, pool, "ap-later", "reviewer", "pass", "a later, short review")
	got, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "ap-now", Verb: "start"})
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("run-%d.md", review)
	if !holds(got, "inbox/"+name, sum) || !strings.Contains(string(got["inbox/history.md"]), "/inbox/"+name) {
		t.Errorf("after a newer review the approval is whole in %s and named:\n%s", name, got["inbox/history.md"])
	}
}

func TestEveryShortenedLineNamesTheWholeText(t *testing.T) {
	ctx, pool := resumedCard(t, "cut", 7804)
	finished(t, ctx, pool, "cut-prev", "engineer", "done", long("own"))
	otherRun(t, ctx, pool, "cut", "cut-other")
	finished(t, ctx, pool, "cut-other", "architect", "done", long("other"))
	addHistory(t, ctx, pool, "cut-now", "gate", "gate.send_back", long("row"), "1 minute")
	addHistory(t, ctx, pool, "cut-now", "card", "card.criteria_edited", long("crit"), "1 minute")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.card_criteria(card, id, ordinal, text) SELECT card_id, 'A1', 1, $2 FROM ao.runs WHERE run_key=$1`, "cut-now", strings.Repeat("c", 2500)+"END-criterion"); err != nil {
		t.Fatal(err)
	}
	got := wake(t, ctx, pool, "cut-now", "deliver")
	marks := regexp.MustCompile(`\(cut; whole text: /inbox/([a-zA-Z0-9.-]+), \d+ characters\)`)
	all := ""
	for _, f := range []string{"inbox/history.md", "inbox/delta.md"} {
		for _, line := range strings.Split(string(got[f]), "\n") {
			if strings.HasSuffix(line, "...") || strings.HasSuffix(line, `..."`) {
				t.Errorf("%s: a cut line that does not say so: %.200s", f, line)
			}
		}
		for _, m := range marks.FindAllStringSubmatch(string(got[f]), -1) {
			if got["inbox/"+m[1]] == nil {
				t.Errorf("%s names /inbox/%s, which was not written", f, m[1])
			}
			all += string(got["inbox/"+m[1]])
		}
		if len(marks.FindAllString(string(got[f]), -1)) == 0 {
			t.Errorf("%s has long text and no mark:\n%s", f, got[f])
		}
	}
	for _, end := range []string{"END-own", "END-other", "END-row", "END-crit", "END-criterion"} {
		if !strings.Contains(all, end) {
			t.Errorf("%s is in no file a cut line names", end)
		}
	}
}

func TestAnAnsweredDecisionKeepsItsWholeTitle(t *testing.T) {
	ctx, pool := resumedCard(t, "dt", 7806)
	title := strings.Repeat("which way ", 40) + "END-title"
	if _, err := pool.Exec(ctx, `WITH d AS (INSERT INTO ao.decisions(project_id,card_id,title,status,raised_by) SELECT c.project_id,c.id,$1,'decided',r.agent_id FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key='dt-now' RETURNING id,card_id,raised_by)
		INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,status,answer,resolved_at,decision_id) SELECT 'k-dt','decision',card_id,raised_by,left($1,120),'resolved','left',now(),id FROM d`, title); err != nil {
		t.Fatal(err)
	}
	if h := string(wake(t, ctx, pool, "dt-now", "deliver")["inbox/history.md"]); !strings.Contains(h, "END-title") {
		t.Errorf("the decision's title is cut in the answers:\n%s", h)
	}
}
