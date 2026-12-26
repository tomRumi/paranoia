package render_test

// Who wrote a send-back, an answer or a comment is named, the words reach the woken run whole, and so does the checker's evidence for each failed criterion (PAR-92).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// spoken is a long text with line breaks, quotes and a forged heading.
func spoken(tag string) string {
	return long(tag) + "\n## \"Quoted\" heading of " + tag + "\nEND2-" + tag
}

// text is the wake message as the harness reads it.
func text(t *testing.T, files map[string][]byte) string {
	t.Helper()
	var m struct{ Text string }
	if err := json.Unmarshal(files["inbox/msg.json"], &m); err != nil {
		t.Fatal(err)
	}
	return m.Text
}

func actor(t *testing.T, ctx context.Context, pool *pgxpool.Pool, kind, name string) (id int64) {
	t.Helper()
	if err := pool.QueryRow(ctx, `WITH i AS (INSERT INTO ao.actors(kind,name) VALUES ($1,$2) ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.actors WHERE name=$2))`, kind, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func must(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

// gate records a gate decision as pkg/engine recordGate does; run 0 is a decision somebody entered, not a run's verdict.
func gate(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key string, by, run int64, chosen, why string) {
	t.Helper()
	must(t, ctx, pool, `INSERT INTO ao.decisions(project_id,card_id,title,kind,status,chosen,why,raised_by,decided_by,decided_at,run_id)
		SELECT project_id,card_id,'Approve on the card','gate','rejected',$3,$4,$2,$2,now(),nullif($5::bigint,0) FROM ao.runs WHERE run_key=$1`, key+"-now", by, chosen, why, run)
}

// answered records an agent's question and its answer as pkg/engine answer does: the item and the history row in one transaction.
func answered(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key string, by int64, text string) {
	t.Helper()
	must(t, ctx, pool, `WITH i AS (INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,status,answer,resolved_at) SELECT $1||'-q','question',card_id,$2,'which way?','resolved',$3,now() FROM ao.runs WHERE run_key=$1 RETURNING card_id)
		INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) SELECT $2,'card','card.answered',c.project_id,c.id,'answered: '||$3 FROM i JOIN ao.cards c ON c.id=i.card_id`, key+"-now", by, text)
}

func both(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key string) (first, resumed map[string][]byte) {
	t.Helper()
	first, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key + "-now", Verb: "start"})
	if err != nil {
		t.Fatal(err)
	}
	return first, wake(t, ctx, pool, key+"-now", "deliver")
}

func TestASendBackIsWholeAndNamesWhoEnteredIt(t *testing.T) {
	for i, c := range []struct{ kind, account, says string }{
		{"user", "helper-login", "helper-login answered the gate"},
		{"agent", "deputy-owner", "deputy-owner (an agent) answered the gate"},
		{"system", "system", "system (the engine) answered the gate"},
	} {
		t.Run(c.kind, func(t *testing.T) {
			key := "sb" + c.kind
			ctx, pool := resumedCard(t, key, 7900+i)
			why := spoken("reason")
			gate(t, ctx, pool, key, actor(t, ctx, pool, c.kind, c.account), 0, "send_back", why)
			first, resumed := both(t, ctx, pool, key)
			for name, f := range map[string][]byte{"history.md": first["inbox/history.md"], "delta.md": resumed["inbox/delta.md"], "resumed history.md": resumed["inbox/history.md"]} {
				if s := string(f); !strings.Contains(s, inFull(why)) || !strings.Contains(s, c.says) || strings.Contains(s, "The owner answered") || strings.Contains(s, "owner answered (their") || strings.Contains(s, "\n## Forged") || strings.Contains(s, "\n## \"Quoted") {
					t.Errorf("%s: whole %v, says %q %v:\n%.900s", name, strings.Contains(s, inFull(why)), c.says, strings.Contains(s, c.says), s)
				}
			}
		})
	}
}

func TestAVerdictsSendBackAndASystemApprovalAreNotAnswers(t *testing.T) {
	ctx, pool := resumedCard(t, "nv", 7910)
	sys := actor(t, ctx, pool, "system", "system")
	var run int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key='nv-prev'`).Scan(&run); err != nil {
		t.Fatal(err)
	}
	gate(t, ctx, pool, "nv", sys, run, "send_back", "A-VERDICT")
	gate(t, ctx, pool, "nv", sys, 0, "approve", "no gate required")
	first, resumed := both(t, ctx, pool, "nv")
	for _, s := range []string{string(first["inbox/history.md"]), string(resumed["inbox/delta.md"])} {
		if strings.Contains(s, "answered the gate") {
			t.Errorf("a run's verdict and the engine's own approval are listed as answers:\n%s", s)
		}
	}
}

func TestAnAnswerAndACommentAreWholeAndNamed(t *testing.T) {
	for i, c := range []struct{ kind, account, says string }{{"user", "helper-login", "helper-login"}, {"agent", "deputy-owner", "deputy-owner (an agent)"}} {
		t.Run(c.kind, func(t *testing.T) {
			key := "an" + c.kind
			ctx, pool := resumedCard(t, key, 7920+i)
			by, ans, com := actor(t, ctx, pool, c.kind, c.account), spoken("answer"), spoken("comment")
			answered(t, ctx, pool, key, by, ans)
			must(t, ctx, pool, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) SELECT $2,'comment','card.comment',project_id,card_id,$3 FROM ao.runs WHERE run_key=$1`, key+"-now", by, com)
			first, resumed := both(t, ctx, pool, key)
			for name, files := range map[string]map[string][]byte{"first": first, "resumed": resumed} {
				main := "inbox/history.md"
				if name == "resumed" {
					main = "inbox/delta.md"
				}
				s := string(files[main])
				if !strings.Contains(s, inFull(ans)) || strings.Contains(s, "\n## Forged") || !strings.Contains(s, c.says+" answered a question") {
					t.Errorf("%s: the answer, whole and by %q:\n%.900s", name, c.says, s)
				}
				found := false
				for f, b := range files {
					found = found || strings.HasPrefix(f, "inbox/history-") && strings.Contains(string(b), com) && strings.Contains(s, "/"+f)
				}
				if !found || !strings.Contains(s, c.account+" (comment)") {
					t.Errorf("%s: the comment, whole in a named file and by %q:\n%.900s", name, c.account, s)
				}
			}
			got, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: key + "-now", Verb: "deliver", Message: ans})
			if err != nil {
				t.Fatal(err)
			}
			if m := text(t, got); !strings.Contains(m, c.says+" answered your question:\n"+inFull(ans)) || strings.Contains(m, "\n## ") {
				t.Errorf("the wake message names %q and carries the whole answer: %.600s", c.says, m)
			}
		})
	}
}

func TestADecisionAnswerNamesWhoDecided(t *testing.T) {
	ctx, pool := resumedCard(t, "de2", 7925)
	by := actor(t, ctx, pool, "agent", "deputy-owner")
	must(t, ctx, pool, `WITH d AS (INSERT INTO ao.decisions(project_id,card_id,title,status,raised_by,decided_by,decided_at) SELECT project_id,card_id,'which colour','decided',agent_id_actor,$1,now() FROM (SELECT r.project_id,r.card_id,$1::bigint AS agent_id_actor FROM ao.runs r WHERE r.run_key='de2-now') x RETURNING id,card_id)
		INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,status,answer,resolved_at,decision_id) SELECT 'k-de2','decision',card_id,$1,'which colour','resolved','blue',now(),id FROM d`, by)
	if h := string(wake(t, ctx, pool, "de2-now", "deliver")["inbox/history.md"]); !strings.Contains(h, "deputy-owner (an agent) answered a decision") {
		t.Errorf("the decision's answer names who decided:\n%s", h)
	}
}

func TestTheTesterIsToldWhichAccountSentItBack(t *testing.T) {
	ctx, pool := resumedCard(t, "te", 7930)
	gate(t, ctx, pool, "te", actor(t, ctx, pool, "agent", "deputy-owner"), 0, "send_back", "fix it")
	must(t, ctx, pool, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE move_role='tester' LIMIT 1) WHERE run_key IN ('te-prev','te-now')`)
	got := wake(t, ctx, pool, "te-now", "deliver")
	if s := string(got["inbox/delta.md"]); !strings.Contains(s, "deputy-owner (an agent) sent the work back") {
		t.Errorf("the tester's line:\n%s", s)
	}
}

func TestTheDeltaNeverDropsAnAnswerOrASendBack(t *testing.T) {
	ctx, pool := resumedCard(t, "lim", 7935)
	by := actor(t, ctx, pool, "user", "helper-login")
	gate(t, ctx, pool, "lim", by, 0, "send_back", "KEEP-SENDBACK")
	answered(t, ctx, pool, "lim", by, "KEEP-ANSWER")
	for i := range 40 {
		addHistory(t, ctx, pool, "lim-now", "run", "card.scope_edited", fmt.Sprint("later ", i), "0 seconds")
	}
	d := string(wake(t, ctx, pool, "lim-now", "deliver")["inbox/delta.md"])
	for _, want := range []string{"KEEP-SENDBACK", "KEEP-ANSWER", "older changes are not listed"} {
		if !strings.Contains(d, want) {
			t.Errorf("delta.md lacks %q:\n%s", want, d)
		}
	}
}

// stored puts a file in the artifact store and returns the artifact's id.
func stored(t *testing.T, ctx context.Context, pool *pgxpool.Pool, dir, mime string, data []byte) (id int64) {
	t.Helper()
	h := sha256.Sum256(data)
	sha := hex.EncodeToString(h[:])
	os.MkdirAll(filepath.Join(dir, sha[:2]), 0o755)
	if err := os.WriteFile(filepath.Join(dir, sha[:2], sha), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,'f',$2,$3) RETURNING id`, sha, mime, len(data)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTheEvidenceOfFailedCriteriaReachesTheEngineer(t *testing.T) {
	ctx, pool := resumedCard(t, "fc", 7940)
	dir := t.TempDir()
	finished(t, ctx, pool, "fc-prev", "engineer", "done", "built it")
	otherRun(t, ctx, pool, "fc", "fc-review")
	review := finished(t, ctx, pool, "fc-review", "reviewer", "send_back", "two fail")
	ev := spoken("evidence")
	res, _ := json.Marshal(map[string]any{"verdict": "send_back", "summary": "two fail", "criteria": []map[string]string{{"id": " a1 ", "grade": "fail", "evidence": ev}, {"id": "A2", "grade": "pass", "evidence": "PASSED-EVIDENCE"}}})
	must(t, ctx, pool, `UPDATE ao.runs SET result=$1 WHERE id=$2`, string(res), review)
	for i, c := range []struct {
		id, by string
		passed bool
	}{{"A1", fmt.Sprintf("R-%d", review), false}, {"A2", fmt.Sprintf("R-%d", review), true}, {"A3", "helper-login", false}} {
		must(t, ctx, pool, `INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT card_id,$1,$2,'does it',$3,$4,now() FROM ao.runs WHERE run_key='fc-now'`, c.id, i, c.passed, c.by)
	}
	must(t, ctx, pool, `INSERT INTO ao.card_criteria(card,id,ordinal,text) SELECT card_id,'A4',3,'not graded yet' FROM ao.runs WHERE run_key='fc-now'`)
	log, png := long("logline"), []byte("\x89PNG-bytes")
	ids := map[string]int64{}
	for _, e := range []struct {
		kind, title, url string
		art              any
	}{
		{"transcript", "The log", "", stored(t, ctx, pool, dir, "text/plain", []byte(log))},
		{"screenshot", "The page", "", stored(t, ctx, pool, dir, "image/png", png)},
		{"link", "The run", "https://ci.example/7", nil},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,url,artifact_id,created_by) SELECT card_id,id,$2,$3,nullif($4,''),$5,(SELECT id FROM ao.actors WHERE name='system') FROM ao.runs WHERE id=$1 RETURNING id`, review, e.kind, e.title, e.url, e.art).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[e.kind] = id
	}
	must(t, ctx, pool, `UPDATE ao.provider_models SET vision=true`) // text only, even for a model that sees pictures
	r := &render.Renderer{Pool: pool, Files: dir}
	first, err := rendered(t, ctx, pool, r, contract.WakeSpec{RunKey: "fc-now", Verb: "start"})
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := rendered(t, ctx, pool, r, contract.WakeSpec{RunKey: "fc-now", Verb: "deliver"})
	if err != nil {
		t.Fatal(err)
	}
	file, shot := fmt.Sprintf("inbox/report-%d.md", ids["transcript"]), fmt.Sprintf("inbox/report-%d.", ids["screenshot"])
	for name, files := range map[string]map[string][]byte{"inbox/history.md": first, "inbox/delta.md": resumed} {
		s := string(files[name])
		for _, want := range []string{inFull(ev), "A3, failed, set by helper-login", "/" + file, "Its file is not text (image/png)", "https://ci.example/7"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s lacks %.80q:\n%.1500s", name, want, s)
			}
		}
		if strings.Contains(s, "PASSED-EVIDENCE") || strings.Contains(s, "A4, failed") || strings.Contains(s, "\n## Forged") {
			t.Errorf("%s: the evidence of a passed criterion, or a forged heading:\n%.1500s", name, s)
		}
		if !holds(files, file, log) || files[shot+"md"] != nil || files[shot+"png"] != nil {
			t.Errorf("%s: the text file is whole and the picture is not given", name)
		}
	}
}

func TestTwoAnswersByTwoAccountsAreEachNamed(t *testing.T) {
	ctx, pool := resumedCard(t, "two", 7945)
	answered(t, ctx, pool, "two", actor(t, ctx, pool, "user", "helper-login"), "FIRST-ANSWER")
	must(t, ctx, pool, `UPDATE ao.inbox_items SET idempotency_key='two-first' WHERE idempotency_key='two-now-q'`)
	answered(t, ctx, pool, "two", actor(t, ctx, pool, "agent", "deputy-owner"), "SECOND-ANSWER")
	d := string(wake(t, ctx, pool, "two-now", "deliver")["inbox/delta.md"])
	for name, answer := range map[string]string{"helper-login": "FIRST-ANSWER", "deputy-owner (an agent)": "SECOND-ANSWER"} {
		if want := name + ` answered a question "which way?":` + "\n> " + answer; !strings.Contains(d, want) {
			t.Errorf("delta.md lacks %q:\n%s", want, d)
		}
		got, err := rendered(t, ctx, pool, &render.Renderer{Pool: pool}, contract.WakeSpec{RunKey: "two-now", Verb: "deliver", Message: answer})
		if err != nil {
			t.Fatal(err)
		}
		if m := text(t, got); !strings.HasPrefix(m, name+" answered your question: "+answer) {
			t.Errorf("the wake message of %s: %.200s", answer, m)
		}
	}
}

// delta.md gives the failed criteria graded since the previous run by others; history.md gives all that fail.
func TestTheDeltaGivesOnlyNewGradesOfOthers(t *testing.T) {
	ctx, pool := resumedCard(t, "old", 7946)
	var prev int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE run_key='old-prev'`).Scan(&prev); err != nil {
		t.Fatal(err)
	}
	otherRun(t, ctx, pool, "old", "old-own")
	own := finished(t, ctx, pool, "old-own", "engineer", "done", "graded myself")
	for i, c := range []struct{ id, by, age string }{
		{"A1", fmt.Sprintf("R-%d", prev), "3 hours"}, {"A2", fmt.Sprintf("R-%d", own), "1 hour"}, {"A3", "helper-login", "3 hours"}, {"A4", "helper-login", "1 minute"},
	} {
		must(t, ctx, pool, `INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT card_id,$1,$2,'does it',false,$3,now()-$4::interval FROM ao.runs WHERE run_key='old-now'`, c.id, i, c.by, c.age)
	}
	got := wake(t, ctx, pool, "old-now", "deliver")
	d, h := string(got["inbox/delta.md"]), string(got["inbox/history.md"])
	for _, id := range []string{"A1", "A2", "A3", "A4"} {
		if strings.Contains(d, id+", failed") != (id == "A4") || !strings.Contains(h, id+", failed") {
			t.Errorf("%s: delta.md gives the new grade only, history.md all:\n%s\n%.900s", id, d, h)
		}
	}
}
