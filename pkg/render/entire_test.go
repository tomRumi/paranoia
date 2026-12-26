package render_test

// Whole texts (PAR-190): a long report and every checker's words reach the next agent, on a first and a resumed wake, also after a run that died; a shortened list names a file with all of it.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/render"
)

// reportOf attaches a report to a run, as a stored file or as its body.
func reportOf(t *testing.T, ctx context.Context, pool *pgxpool.Pool, run int64, artifact any, body string) (id int64) {
	t.Helper()
	if err := pool.QueryRow(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,body,artifact_id,created_by) SELECT card_id,id,'report','r',NULLIF($3,''),$2,(SELECT id FROM ao.actors WHERE name='system') FROM ao.runs WHERE id=$1 RETURNING id`, run, artifact, body).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func wakeWith(t *testing.T, ctx context.Context, pool *pgxpool.Pool, r *render.Renderer, key, verb string) map[string][]byte {
	t.Helper()
	files, err := rendered(t, ctx, pool, r, contract.WakeSpec{RunKey: key, Verb: verb})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestLongReportsAndEveryCheckersWordsArriveWhole(t *testing.T) {
	ctx, pool := resumedCard(t, "en", 7821)
	dir := t.TempDir()
	r := &render.Renderer{Pool: pool, Files: dir}
	proposal := strings.Repeat("ő", 30000) + "END-PROPOSAL"
	mine := finished(t, ctx, pool, "en-prev", "engineer", "done", "proposed")
	ids := []int64{reportOf(t, ctx, pool, mine, stored(t, ctx, pool, dir, "text/plain", []byte(proposal)), "")}
	otherRun(t, ctx, pool, "en", "en-reader")
	must(t, ctx, pool, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer') WHERE run_key='en-reader'`)
	if got := wakeWith(t, ctx, pool, r, "en-reader", "start"); string(got[fmt.Sprintf("inbox/report-%d.md", ids[0])]) != proposal+"\n" {
		t.Error("the reviewer's run does not hold the whole proposal")
	}
	first := finished(t, ctx, pool, "en-reader", "reviewer", "send_back", "FIRST-WORDS")
	ids = append(ids, reportOf(t, ctx, pool, first, nil, "OLDER-REPORT"))
	otherRun(t, ctx, pool, "en", "en-second")
	second := finished(t, ctx, pool, "en-second", "reviewer", "approve", "SECOND-WORDS")
	review := strings.Repeat("é", 30000) + "END-REVIEW"
	ids = append(ids, reportOf(t, ctx, pool, second, stored(t, ctx, pool, dir, "text/plain", []byte(review)), ""))
	otherRun(t, ctx, pool, "en", "en-test")
	finished(t, ctx, pool, "en-test", "tester", "pass", "TESTER-WORDS")

	for verb, file := range map[string]string{"start": "inbox/history.md", "deliver": "inbox/delta.md"} {
		got := wakeWith(t, ctx, pool, r, "en-now", verb)
		s := string(got[file])
		if string(got[fmt.Sprintf("inbox/report-%d.md", ids[2])]) != review+"\n" {
			t.Errorf("%s: the approving reviewer's report is not whole", verb)
		}
		for _, want := range []string{"> SECOND-WORDS", "> TESTER-WORDS", fmt.Sprintf("/inbox/report-%d.md, %d characters (newest of reviewer)", ids[2], 30010), fmt.Sprintf("/inbox/report-%d.md, 12 characters\n", ids[1])} {
			if !strings.Contains(s, want) {
				t.Errorf("%s: %s lacks %q:\n%s", verb, file, want, s)
			}
		}
		if strings.Contains(s, "> FIRST-WORDS") {
			t.Errorf("%s: a replaced review is given in full", verb)
		}
	}
}

// The order the ids have in life: the review, the engineer's run that dies, its retry.
func TestARunThatDiedDoesNotHideWhatItWasGiven(t *testing.T) {
	ctx, pool := resumedCard(t, "dd", 7822)
	finished(t, ctx, pool, "dd-prev", "engineer", "done", "proposed")
	otherRun(t, ctx, pool, "dd", "dd-review")
	rev := finished(t, ctx, pool, "dd-review", "reviewer", "approve", "CONDITION-ONE")
	ev := reportOf(t, ctx, pool, rev, nil, "CONDITIONS")
	must(t, ctx, pool, `UPDATE ao.runs SET created_at=now()-interval '60 minutes', started_at=now()-interval '59 minutes' WHERE id=$1`, rev)
	must(t, ctx, pool, `UPDATE ao.evidence SET created_at=now()-interval '51 minutes' WHERE id=$1`, ev)
	insertRunLike(t, ctx, pool, "dd-now", "dd-dead", "failed", true, "", "30 minutes")
	must(t, ctx, pool, `INSERT INTO ao.log_lines(run_id, seq, kind, text) SELECT id, 1, 'tool', 'read /inbox/ready.md' FROM ao.runs WHERE run_key='dd-dead'`)
	insertRunLike(t, ctx, pool, "dd-now", "dd-again", "starting", false, "", "0 seconds")
	must(t, ctx, pool, `DELETE FROM ao.runs WHERE run_key='dd-now'`)
	d := string(wake(t, ctx, pool, "dd-again", "deliver")["inbox/delta.md"])
	for _, want := range []string{"> CONDITION-ONE", fmt.Sprintf("/inbox/report-%d.md", ev), "did not end well"} {
		if !strings.Contains(d, want) {
			t.Errorf("the retry's delta lacks %q:\n%s", want, d)
		}
	}
	// once a run started after them has ended well, they are not told again
	must(t, ctx, pool, `UPDATE ao.runs SET status='ok', reason=NULL, started_at=now(), ended_at=now() WHERE run_key='dd-again'`)
	insertRunLike(t, ctx, pool, "dd-again", "dd-later", "starting", false, "", "0 seconds")
	if d := string(wake(t, ctx, pool, "dd-later", "deliver")["inbox/delta.md"]); strings.Contains(d, "CONDITION-ONE") || strings.Contains(d, "did not end well") {
		t.Errorf("told twice:\n%s", d)
	}
}

func TestEveryShortenedListAndTheRecallNameTheWholeFile(t *testing.T) {
	ctx, pool := resumedCard(t, "ls", 7823)
	for i := range 70 {
		addHistory(t, ctx, pool, "ls-now", "comment", "card.comment", fmt.Sprintf("NOTE-%02d", i), fmt.Sprintf("%d minutes", 100-i))
	}
	for i := range 12 {
		key := fmt.Sprintf("ls-r%d", i)
		otherRun(t, ctx, pool, "ls", key)
		finished(t, ctx, pool, key, "architect", "done", fmt.Sprintf("RUN-%02d", i))
	}
	_, recall := memory.Brief([]memory.Recalled{{Server: "project_memory", Text: strings.Repeat("é", 4000) + "\nEND-RECALL"}})
	must(t, ctx, pool, `UPDATE ao.runs SET recall_status='ok', recall_md=$1 WHERE run_key='ls-now'`, recall)
	got := wake(t, ctx, pool, "ls-now", "start")
	hist := string(got["inbox/history.md"])
	for file, in := range map[string]struct{ text, first string }{"history-all.md": {hist, "NOTE-00"}, "runs-all.md": {hist, "RUN-00"}, "recall.md": {string(got["inbox/ready.md"]), "END-RECALL"}} {
		whole := string(got["inbox/"+file])
		if !strings.Contains(whole, in.first) || strings.Contains(in.text, in.first) || !strings.Contains(in.text, "/inbox/"+file+", ") {
			t.Errorf("%s: holds %v, and the text that shortens it names it %v", file, strings.Contains(whole, in.first), strings.Contains(in.text, "/inbox/"+file+", "))
		}
	}
}

// A checker's id as it was typed before the broker stored one form: space of any kind around it.
func TestTheEvidenceOfAFailSurvivesAnOddlyTypedID(t *testing.T) {
	ctx, pool := resumedCard(t, "id", 7824)
	finished(t, ctx, pool, "id-prev", "engineer", "done", "x")
	for i, id := range []string{"A1\n", "\tA1", "A1\u00a0", " a1 "} {
		key := fmt.Sprintf("id-r%d", i)
		otherRun(t, ctx, pool, "id", key)
		rv := finished(t, ctx, pool, key, "reviewer", "send_back", "s")
		res, _ := json.Marshal(map[string]any{"verdict": "send_back", "summary": "s", "criteria": []map[string]string{{"id": id, "grade": "fail", "evidence": "SAW-IT"}}})
		must(t, ctx, pool, `UPDATE ao.runs SET result=$1 WHERE id=$2`, string(res), rv)
		must(t, ctx, pool, `DELETE FROM ao.card_criteria`)
		must(t, ctx, pool, `INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT card_id,'A1',1,'x',false,$1,now() FROM ao.runs WHERE run_key='id-now'`, fmt.Sprintf("R-%d", rv))
		if d := string(wake(t, ctx, pool, "id-now", "deliver")["inbox/delta.md"]); !strings.Contains(d, "SAW-IT") {
			t.Errorf("id %q lost its evidence:\n%s", id, d)
		}
	}
}

func TestARenderWaitsForAReportBeingImported(t *testing.T) {
	ctx, pool := resumedCard(t, "im", 7825)
	dir := t.TempDir()
	mine := finished(t, ctx, pool, "im-prev", "engineer", "done", "x")
	ev := reportOf(t, ctx, pool, mine, nil, "")
	must(t, ctx, pool, `UPDATE ao.evidence SET outbox_path='evidence/r.md' WHERE id=$1`, ev)
	art := stored(t, ctx, pool, dir, "text/plain", []byte("IMPORTED-LATE"))
	done := make(chan error, 1)
	go func() {
		time.Sleep(time.Second)
		_, err := pool.Exec(ctx, `UPDATE ao.evidence SET artifact_id=$2 WHERE id=$1`, ev, art)
		done <- err
	}()
	got := wakeWith(t, ctx, pool, &render.Renderer{Pool: pool, Files: dir, ImportWait: 20 * time.Second}, "im-now", "start")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if string(got[fmt.Sprintf("inbox/report-%d.md", ev)]) != "IMPORTED-LATE\n" {
		t.Errorf("the run started without the report:\n%s", got["inbox/history.md"])
	}
}

// The call that starts a container has one bound for the render and the start: a file that never arrives must not use it up.
func TestARenderDoesNotWaitPastItsCallForAFileThatNeverArrives(t *testing.T) {
	ctx, pool := resumedCard(t, "nv", 7826)
	mine := finished(t, ctx, pool, "nv-prev", "engineer", "done", "x")
	ev := reportOf(t, ctx, pool, mine, nil, "")
	must(t, ctx, pool, `UPDATE ao.evidence SET outbox_path='evidence/r.md' WHERE id=$1`, ev)
	bounded, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	got := wakeWith(t, bounded, pool, &render.Renderer{Pool: pool, Files: t.TempDir(), ImportWait: time.Minute}, "nv-now", "start")
	if !strings.Contains(string(got["inbox/history.md"]), "not imported yet") {
		t.Errorf("the inbox does not say the file is missing:\n%s", got["inbox/history.md"])
	}
}
