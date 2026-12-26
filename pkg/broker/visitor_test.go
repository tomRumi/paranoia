package broker

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"agent_orchestrator/pkg/evidence"
)

// Visitor evidence (owner, 2026-11-10: every gate passed on a site whose frontend did not work). A tester's pass on a project whose connector names a website is refused unless the
// product holds two screenshots stored as real images AND the broker's own look at the site finds it healthy. It does not read the order of the agent's browser calls. The pass of a project
// with no site is untouched.
func TestATestersPassOnASiteNeedsTheVisitorEvidence(t *testing.T) {
	var broken atomic.Bool
	siteURL := "https://shop.example.test"

	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence=jsonb_build_object('kind','web','url',$1::text), connector='fake' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$2)`, siteURL, w.runID)
	w.serve()
	w.b.Health = func(ctx context.Context, project int64, touched []string) (string, error) { // the target's own health (the connector's verb), as the admin side answers it
		if broken.Load() {
			return "bad: /assets/style.css", nil
		}
		return "", nil
	}
	cs := w.session("factory")
	submit := func() (string, bool) {
		res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"layout"}, "criteria": okA1})
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	refused := func(name string, words ...string) {
		t.Helper()
		out, isErr := submit()
		if !isErr {
			t.Fatalf("%s: the pass was accepted", name)
		}
		for _, x := range words {
			if !strings.Contains(out, x) {
				t.Errorf("%s: the refusal must say %q, got %q", name, x, out)
			}
		}
		if v := w.q(`(SELECT coalesce(result->>'verdict','') FROM ao.runs WHERE id=$1)`, w.runID); v != "" {
			t.Errorf("%s: a refused pass was recorded (%q)", name, v)
		}
	}

	// the words of the pass alone: nothing of a browser in the record
	refused("no screenshots", "stored screenshot")

	// two evidence rows pointing at files; one was refused by the importer (not an image: no artifact, the words on the row), one is stored
	var actor int64
	w.pool.QueryRow(ctxB, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&actor)
	var cardID int64
	w.pool.QueryRow(ctxB, `SELECT card_id FROM ao.runs WHERE id=$1`, w.runID).Scan(&cardID)
	var art int64
	w.pool.QueryRow(ctxB, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ('bb22','desktop.png','image/png',4000) RETURNING id`).Scan(&art)
	w.pool.Exec(ctxB, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'screenshot','shot0','[the file was not imported: evidence/s0.html is text/html, not an image: a screenshot must be a PNG, JPEG or WebP image]',$3)`, cardID, w.runID, actor)
	w.pool.Exec(ctxB, `INSERT INTO ao.evidence(card_id, run_id, kind, title, outbox_path, artifact_id, created_by) VALUES ($1,$2,'screenshot','shot1','evidence/s1.png',$3,$4)`, cardID, w.runID, art, actor)
	refused("one of two files is not an image", "1 stored screenshot", "evidence/s0.html is text/html, not an image")
	var art0 int64 // the agent attached a real image instead
	w.pool.QueryRow(ctxB, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ('aa11','phone.png','image/png',4000) RETURNING id`).Scan(&art0)
	w.pool.Exec(ctxB, `UPDATE ao.evidence SET artifact_id=$1 WHERE title='shot0'`, art0)

	// everything is there, but the target's health says it does not work: the broker's look refuses the pass whatever the agent did
	broken.Store(true)
	refused("a target whose health is bad", "does not work", "style.css")

	broken.Store(false)
	if out, isErr := submit(); isErr {
		t.Fatalf("a pass with the visitor evidence on a healthy site was refused: %s", out)
	}

	// a bug is reported without the evidence: only a PASS needs it
	w.pool.Exec(ctxB, `UPDATE ao.runs SET result=NULL WHERE id=$1`, w.runID)
	if res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "bug", "summary": "stylesheet 403", "ruled_out": []string{"menu"}, "criteria": okA1}); err != nil || res.IsError {
		t.Errorf("a bug report needs no visitor evidence: %v %v", err, res)
	}
}

// A project that declares no evidence kind: the pass is refused in words that say where the owner sets it. A pass without a kind of proof is a pass without evidence.
func TestAPassOnAProjectWithoutADeclaredEvidenceKindIsRefusedInWords(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.serve()
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1})
	out := ""
	if err != nil {
		out = err.Error()
	} else if res.IsError {
		out = textOf(res)
	} else {
		t.Fatal("a pass on a project with no declared evidence kind was accepted")
	}
	if !strings.Contains(out, "declares no evidence kind") || !strings.Contains(out, "the owner sets it in the project's settings") {
		t.Errorf("the refusal must say so in words, got %q", out)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='tool.evidence_undeclared')`); n != "0" {
		t.Errorf("no pass was accepted, so nothing is recorded as accepted on a word: %s", n)
	}
	// the same tester may still report what it saw
	if res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "bug", "summary": "x", "ruled_out": []string{"x"}, "criteria": okA1}); err != nil || res.IsError {
		t.Errorf("a bug report needs no evidence kind: %v %v", err, res)
	}
}

// Run e, 4.3: a refusal that is the project's configuration (no kind, an unknown or unbuilt kind, web without an address) is recorded on the run as a typed one: the owner's sentence and the page
// that fixes it, so the engine stops the card with them instead of retrying a "harness crash". A refusal that is the run's own work (files not shown yet) records none.
func TestAConfigurationRefusalIsRecordedOnTheRunWithItsFix(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.serve()
	submit := func() {
		t.Helper()
		if res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1}); err == nil && !res.IsError {
			t.Fatal("the pass was accepted")
		}
	}
	submit()
	var text, href, label string
	if err := w.pool.QueryRow(ctxB, `SELECT summary, after->'fix'->>'href', after->'fix'->>'label' FROM ao.history WHERE action='run.refused' AND run_id=$1`, w.runID).Scan(&text, &href, &label); err != nil {
		t.Fatalf("no typed refusal on the run: %v", err)
	}
	if !strings.Contains(text, "declares no evidence kind") || !strings.Contains(text, "project's settings") || !strings.HasSuffix(href, "/settings#evidence_kind") || label == "" {
		t.Errorf("sentence %q, fix %q %q", text, href, label)
	}
	// the run's own work missing is not a configuration stop
	before := w.q(`(SELECT count(*) FROM ao.history WHERE action='run.refused')`) // the history is append-only
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	submit()
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='run.refused')`); n != before {
		t.Errorf("a refusal for the run's own missing work was recorded as a configuration one: %s rows, were %s", n, before)
	}
}

// productRecordsTheChange does what the product itself does for a run of a project of the kind files: the app writes the diff of the card's branch (cmd/ao/change.go recordChange) and the harness's
// event stream, collected by the product, holds the run's own tool calls. Neither is written by the agent.
func productRecordsTheChange(w *world, diff string) {
	w.pool.Exec(ctxB, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT card_id, id, 'branch_diff', 'Changed files', $2, (SELECT id FROM ao.actors WHERE name='system') FROM ao.runs WHERE id=$1`, w.runID, diff)
}

func productRecordsACommand(w *world) {
	commandEnded(w, 0)
}

// commandEnded is the record of a run_check the app closed with this exit code.
func commandEnded(w *world, exit int) {
	w.pool.Exec(ctxB, `INSERT INTO ao.run_checks(run_id, card_id, command, state, exit_code, closed_at) SELECT id, card_id, './check.sh', 'done', $2, now() FROM ao.runs WHERE id=$1`, w.runID, exit)
}

// The kind `files`: a change whose user meets files or code. A pass needs the changed files from the PRODUCT's own diff of the card's branch and a command the run's recorded tool calls show ended
// ok. Text the agent attaches (a diff, a transcript) is never the proof: the review of slice 6 (R3) passed it with made-up text.
func TestAPassOnAFilesProjectRestsOnTheProductsRecordNotOnAgentText(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.serve()
	cs := w.session("factory")
	submit := func() (string, bool) {
		res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1})
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	if out, isErr := submit(); !isErr || !strings.Contains(out, "no record of the changed files") || !strings.Contains(out, "through run_check ended with exit code 0") {
		t.Fatalf("no record: the refusal must name both, got %v %q", isErr, out)
	}
	// made-up text, attached the way the old rule asked for: it proves nothing
	for kind, body := range map[string]string{"diff": "--- a/x\n+++ b/x\n+one line", "transcript": "$ ./check.sh\nok\nexit 0"} {
		if res, err := callTool(t, cs, "attach_evidence", map[string]any{"kind": kind, "title": kind + " of the change", "body": body}); err != nil || res.IsError {
			t.Fatalf("attach %s: %v %v", kind, err, res)
		}
	}
	if out, isErr := submit(); !isErr || !strings.Contains(out, "no record of the changed files") || !strings.Contains(out, "through run_check ended with exit code 0") {
		t.Fatalf("made-up attached text was accepted as proof, got %v %q", isErr, out)
	}
	// the agent cannot write the product's kind of row
	if res, err := callTool(t, cs, "attach_evidence", map[string]any{"kind": "branch_diff", "title": "mine", "body": "+forged"}); err == nil && !res.IsError {
		t.Fatal("an agent attached evidence of the product's own kind branch_diff")
	}
	if n := w.q(`(SELECT count(*) FROM ao.evidence WHERE kind='branch_diff')`); n != "0" {
		t.Fatalf("a branch_diff row exists that the product did not write: %s", n)
	}
	// the product's diff alone is not enough; a command that FAILED does not count; one that ended ok does
	productRecordsTheChange(w, "diff --git a/x b/x\n--- a/x\n+++ b/x\n+one line")
	if out, isErr := submit(); !isErr || strings.Contains(out, "no record of the changed files") || !strings.Contains(out, "through run_check ended with exit code 0") {
		t.Fatalf("with the product's diff only, the refusal must ask for the command only, got %v %q", isErr, out)
	}
	// lines the agent can write into its own log say the same; they are not the record
	w.pool.Exec(ctxB, `INSERT INTO ao.log_lines(run_id, seq, kind, text) VALUES ($1,9000,'tool','shell {"cmd":"./check.sh"}'), ($1,9001,'tool','result ok')`, w.runID)
	commandEnded(w, 1)
	if out, isErr := submit(); !isErr || !strings.Contains(out, "through run_check ended with exit code 0") {
		t.Fatalf("a failed command and hand-written lines counted as a command run: %v %q", isErr, out)
	}
	productRecordsACommand(w)
	if out, isErr := submit(); isErr {
		t.Fatalf("a pass with the product's diff and a command through run_check was refused: %s", out)
	}
}

func TestAPassOnAKindWhoseRuleIsNotBuiltIsRefusedInWords(t *testing.T) {
	for _, kind := range []string{"cli", "library", "api"} {
		w := newWorld(t, opts{mode: "ro"})
		setCriteria(w, "the page works")
		w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
		w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence=jsonb_build_object('kind',$1::text) WHERE id=(SELECT project_id FROM ao.runs WHERE id=$2)`, kind, w.runID)
		w.serve()
		res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1})
		out := ""
		if err != nil {
			out = err.Error()
		} else if res.IsError {
			out = textOf(res)
		} else {
			t.Fatalf("%s: the pass was accepted", kind)
		}
		if !strings.Contains(out, kind) || !strings.Contains(out, "not built yet") {
			t.Errorf("%s: the refusal must say the %s rule is not built yet, got %q", kind, kind, out)
		}
	}
}

// The broker runs as its own database role (ao_broker, migrations/0002_roles.sql). A rule that reads a table the role has no grant on works in these tests (they run as the owner) and fails in
// the deployed broker with "permission denied" (found by the owner's site acceptance run: submit_result could not check any tester pass). So the grants of every column a broker-side rule reads
// are asserted here, once, with the role itself.
func TestTheBrokerRoleCanReadWhatItsEvidenceRulesRead(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	var exists bool
	w.pool.QueryRow(ctxB, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_broker')`).Scan(&exists)
	if !exists {
		t.Skip("no ao_broker role in this cluster")
	}
	for _, c := range [][2]string{{"run_checks", "run_id"}, {"run_checks", "state"}, {"run_checks", "exit_code"}, {"artifacts", "id"}, {"artifacts", "mime"}, {"artifacts", "size_bytes"},
		{"effects", "kind"}, {"effects", "card_id"}, {"effects", "status"}, {"effects", "started_at"}, {"effects", "output"}, {"evidence", "run_id"}, {"evidence", "id"}, {"evidence", "card_id"}, {"evidence", "kind"}, {"evidence", "body"}, {"evidence", "artifact_id"},
		{"projects", "connector_config"}, {"projects", "evidence"}} {
		var ok bool
		if err := w.pool.QueryRow(ctxB, `SELECT has_column_privilege('ao_broker', 'ao.'||$1, $2, 'SELECT')`, c[0], c[1]).Scan(&ok); err != nil || !ok {
			t.Errorf("ao_broker cannot read ao.%s.%s (err %v)", c[0], c[1], err)
		}
	}
}

// The product's record of an unchanged branch (its sentence, not a diff) is no change: a tester's pass on a files project is refused with the reason. A project that keeps no repository says so in its
// own words and is judged by the command alone; a record with a diff in it passes. The newest record of the run is the one read.
func TestAPassOnAFilesProjectNeedsABranchThatChangesAFile(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the page works")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.serve()
	cs := w.session("factory")
	submit := func() (string, bool) {
		res, err := callTool(t, cs, "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1})
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	productRecordsACommand(w)
	productRecordsTheChange(w, "The card's branch card/X-1 changes no file against main.")
	if out, isErr := submit(); !isErr || !strings.Contains(out, "changes no file") {
		t.Fatalf("a pass on a branch that is main was not refused with the reason: %v %q", isErr, out)
	}
	productRecordsTheChange(w, evidence.NoRepositoryText)
	if out, isErr := submit(); isErr {
		t.Fatalf("a project with no repository is judged by the command alone: %s", out)
	}
	productRecordsTheChange(w, "The card's branch card/X-1 changes no file against main.")
	productRecordsTheChange(w, "diff --git a/x b/x\n--- a/x\n+++ b/x\n+one line")
	if out, isErr := submit(); isErr {
		t.Fatalf("a pass on a branch with a change (the newest record) was refused: %s", out)
	}
}
