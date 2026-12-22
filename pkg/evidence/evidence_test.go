package evidence_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// "Reviewer read the target system" is a read of the TARGET: an allowed, ok, read-class call on a server that is not a memory server. The start of every run recalls on the
// run's memory servers (D17), and an agent may recall from its own notebook; neither is a read of the target, so neither may pass the gate. Needs the database: NOT SEEN on the Mac.
func TestAReadOfMemoryIsNotAReadOfTheTarget(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil { // InsertRun needs the seeded project and agent
		t.Fatal(err)
	}
	key := "k-evidence"
	runID, cardID, err := dbtest.InsertRun(ctx, pool, key, "ro", "", 901)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID)
	x(`INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy, require_tools, keeps) VALUES ('agent_memory','http','http://x/mcp','gateway_allowlist','{}',true),
		('shared_memory','http','http://y/mcp','gateway_allowlist','{}',true), ('site','http','http://z/mcp','gateway_allowlist','{}',false)
		ON CONFLICT (name) WHERE removed_at IS NULL DO UPDATE SET keeps=EXCLUDED.keeps`) // the seed registers the project/agent/shared memory servers already
	call := func(server string) {
		x(`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status) VALUES ($1,$2,'recall','read',true,'ok')`, runID, server)
	}
	gate := &graph.Node{ID: "n9", Type: "gate"}
	{
		label := "Reviewer read the target system"
		gate.Cfg.Evidence = graph.EvidenceList{{Kind: "reviewer_check", Label: label, Required: true, Check: json.RawMessage(`{"server_not":"project_memory","class":"read"}`)}}
		missing := func() []string {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, runID) // the reviewer's own entry is judged by its run's session
			if err != nil {
				t.Fatal(err)
			}
			return m
		}
		x(`DELETE FROM ao.tool_calls WHERE run_id=$1`, runID)
		call("agent_memory")
		call("shared_memory")
		call("project_memory")
		if m := missing(); len(m) != 1 {
			t.Errorf("%s: the recalls on memory servers passed the gate (missing = %v)", label, m)
		}
		call("site")
		if m := missing(); len(m) != 0 {
			t.Errorf("%s: a real read of the target did not pass (missing = %v)", label, m)
		}
	}
}

// A gate that asks for a diff is not passed by a file of kind diff alone: the product's own record of the card's branch against main (kind branch_diff, cmd/ao/change.go) must show a change.
// A branch that is main has nothing to review, whatever the run attached (a real agent can attach a diff file without changing anything). Needs the database: NOT SEEN on the Mac.
func TestADiffGateNeedsARealChange(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "k-diff", "rw", "", 902)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID)
	gate := &graph.Node{ID: "n9", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "diff", Label: "Diff", Required: true}}
	missing := func() []string {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, 0)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	record := func(body string) {
		x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files',$3,(SELECT id FROM ao.actors WHERE name='system'))`, cardID, runID, body)
	}
	x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'diff','Diff','a file the run wrote',(SELECT id FROM ao.actors WHERE name='system'))`, cardID, runID)
	if m := missing(); len(m) != 1 || m[0] != evidence.NoRecordText {
		t.Errorf("no record of the branch at all must not pass the gate (the product writes one at every run's start): %v", m)
	}
	record(evidence.NoRepositoryText)
	if m := missing(); len(m) != 0 {
		t.Errorf("a project that keeps no repository has no branch to compare: %v", m)
	}
	record(evidence.NoChange("card/X-1"))
	if m := missing(); len(m) != 1 || m[0] != evidence.NoChangeText {
		t.Errorf("a branch equal to main passed the diff gate or was worded differently: %v", m)
	}
	record("diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -0,0 +1 @@\n+x\n")
	if m := missing(); len(m) != 0 {
		t.Errorf("a branch with a change (the newest record) did not pass: %v", m)
	}
}

// One reading of the record: a diff is a change; the two sentences and an empty body are not.
func TestOnlyADiffIsAChange(t *testing.T) {
	for body, want := range map[string]bool{"diff --git a/f b/f\n+x\n": true, evidence.NoChange("card/X-1"): false, evidence.NoRepositoryText: false, "": false} {
		if got := evidence.Changed(body); got != want {
			t.Errorf("Changed(%q) = %v, want %v", body, got, want)
		}
	}
}

// Once a card's change is merged, main equals the branch and the product's newest record of the branch is the sentence "no change"; the change a pass rests on is then the one that was published
// (evidence.Published, shared with pkg/proof). A branch that is main with no published change of this card stays without one. Needs the database: NOT SEEN on the Mac.
func TestAPublishedCardKeepsItsChange(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "k-pub", "rw", "", 903)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID)
	gate := &graph.Node{ID: "n9", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "diff", Label: "Diff", Required: true}}
	x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'diff','Diff','a file the run wrote',(SELECT id FROM ao.actors WHERE name='system'))`, cardID, runID)
	record := func(body string) {
		x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files',$3,(SELECT id FROM ao.actors WHERE name='system'))`, cardID, runID, body)
	}
	missing := func() []string {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, 0)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	published := func() string {
		b, err := evidence.Published(ctx, pool, cardID, evidence.NoChange("card/X-1"))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const diff = "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -0,0 +1 @@\n+x\n"
	// (c) before the publish the newest record is the card's change, as it was
	record(diff)
	if m := missing(); len(m) != 0 || published() != evidence.NoChange("card/X-1") {
		t.Errorf("a card with a diff before its publish changed: %v", m)
	}
	// (b) the branch is main and nothing of this card was published: still no change
	record(evidence.NoChange("card/X-1"))
	if m := missing(); len(m) != 1 || m[0] != evidence.NoChangeText || published() != evidence.NoChange("card/X-1") {
		t.Errorf("a branch equal to main with no published change passed: %v", m)
	}
	// (a) the publish is done: the change that was published is the card's change
	x(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) SELECT 'k:publish','publish','verify_first','done',project_id,id FROM ao.cards WHERE id=$1`, cardID)
	if m := missing(); len(m) != 0 {
		t.Errorf("a published card's change was lost to the empty branch: %v", m)
	}
	if got := published(); got != diff {
		t.Errorf("Published = %q, want the diff that was published", got)
	}
	// (d) the card is re-placed (pkg/engine/move.go) and its new placement has an empty branch: the old placement's published diff is not this placement's change
	x(`UPDATE ao.cards SET placement_seq=placement_seq+1 WHERE id=$1`, cardID)
	var run2 int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT 'card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':y', kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, 'k-pub-2' FROM ao.runs WHERE id=$2 RETURNING id`, cardID, runID).Scan(&run2); err != nil {
		t.Fatal(err)
	}
	x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'diff','Diff','a file the second placement wrote',(SELECT id FROM ao.actors WHERE name='system'))`, cardID, run2)
	x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files',$3,(SELECT id FROM ao.actors WHERE name='system'))`, cardID, run2, evidence.NoChange("card/X-1"))
	if m := missing(); len(m) != 1 || m[0] != evidence.NoChangeText || published() != evidence.NoChange("card/X-1") {
		t.Errorf("a re-placed card with an empty branch passed on the old placement's published diff: %v", m)
	}
}

// Real run 3 (problem 9): a project whose evidence kind is files has no screen, and the Build gate sent its card back for Screenshots. A screenshot entry is asked only of a project that declares web
// (or none yet, which cannot pass a tester anyway); the other entries are asked of every kind. Needs the database: NOT SEEN on the Mac.
func TestAScreenshotIsOnlyAskedOfAWebProject(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "k-shot", "rw", "", 903)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID)
	x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files',$3,(SELECT id FROM ao.actors WHERE name='system'))`, cardID, runID, evidence.NoRepositoryText)
	gate := &graph.Node{ID: "n9", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "screenshot", Label: "Screenshots", Required: true}, {Kind: "diff", Label: "Diff", Required: true}}
	missing := func(kind string) []string {
		x(`UPDATE ao.projects SET evidence=CASE WHEN $1='' THEN '{}'::jsonb ELSE jsonb_build_object('kind',$1::text) END WHERE id=(SELECT project_id FROM ao.cards WHERE id=$2)`, kind, cardID)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, 0)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, kind := range []string{"web", ""} {
		if m := missing(kind); len(m) != 2 { // no screenshot, and the diff entry has no file either
			t.Errorf("a project of kind %q is asked for the screenshot: missing %v", kind, m)
		}
	}
	for _, kind := range []string{"files", " Files"} {
		m := missing(kind)
		for _, s := range m {
			if strings.Contains(s, "Screenshots") {
				t.Errorf("a project of kind %q is asked for the screenshot: missing %v", kind, m)
			}
		}
		if len(m) != 1 {
			t.Errorf("a project of kind %q is still asked for the diff: missing %v", kind, m)
		}
	}
}

// Real run 4 (problem 2): "Reviewer read the target system" wants a read-class call on a tool server that keeps no notes. A project that declares the evidence kind files has no screen and no tool server
// of its own to read, so no reviewer of it could ever approve at the proposal gate. What the gate asks follows the project, as the screenshot does (Asked): for a files project the reviewer's own look is
// a command or a read it made with its own tools on the repository (any tool step of its own session); for any other project the read of a tool server stays.
func TestTheReviewersOwnReadFollowsTheProjectsEvidenceKind(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "k-own-read", "ro", "", 904)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID)
	gate := &graph.Node{ID: "n7", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "reviewer_check", Label: "Reviewer read the target system", Required: true, Check: json.RawMessage(`{"server_not":"project_memory","class":"read"}`)}}
	missing := func(kind string) []string {
		x(`UPDATE ao.projects SET evidence=CASE WHEN $1='' THEN '{}'::jsonb ELSE jsonb_build_object('kind',$1::text) END WHERE id=(SELECT project_id FROM ao.cards WHERE id=$2)`, kind, cardID)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, runID)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, kind := range []string{"files", " Files"} {
		if m := missing(kind); len(m) != 1 {
			t.Errorf("a files project: a reviewer that looked at nothing is still refused: %v", m)
		}
	}
	// the harnesses write one tool line for every call and result: none of these is the reviewer's own look (probes of the T1 review)
	for name, lines := range map[string][]string{
		"a read of the inbox":        {`Read {"file_path":"/inbox/ready.md"}`, "result ok"},
		"a command that failed":      {`Bash {"command":"git diff"}`, "result failed"},
		"the result call itself":     {`mcp__ao__submit_result {"verdict":"pass"}`, "result ok"},
		"the result call, bare line": {`mcp__ao__submit_result {"verdict":"pass"}`},
		"a command with no end":      {`Bash true`},
		"a read that climbs out":     {`Read {"file_path":"/work/../etc/passwd"}`, "result ok"},
		"a read of /workshop":        {`Read {"file_path":"/workshop/x"}`, "result ok"},
	} {
		x(`DELETE FROM ao.log_lines WHERE run_id=$1`, runID)
		for i, l := range lines {
			x(`INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,$2,'tool',$3)`, runID, i+1, l)
		}
		if m := missing("files"); len(m) != 1 {
			t.Errorf("a files project: %s is not the reviewer's own look: %v", name, m)
		}
	}
	for name, lines := range map[string][]string{
		"a command that ended ok (claude)": {`Bash {"command":"git diff origin/main"}`, "result ok"},
		"a command that ended ok (pi)":     {`bash {"command":"git diff origin/main"}`, "bash ok"},
		"a read under /work":               {`Read {"file_path":"/work/main.go"}`, "result ok"},
		"a read under /work (pi)":          {`read {"path":"/work/main.go"}`, "read ok"},
	} {
		x(`DELETE FROM ao.log_lines WHERE run_id=$1`, runID)
		for i, l := range lines {
			x(`INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,$2,'tool',$3)`, runID, i+1, l)
		}
		for _, kind := range []string{"files", " Files"} {
			if m := missing(kind); len(m) != 0 {
				t.Errorf("a files project has no tool server: %s is the reviewer's own look (project kind %q): %v", name, kind, m)
			}
		}
	}
	x(`DELETE FROM ao.log_lines WHERE run_id=$1`, runID)
	x(`INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'tool','Bash {"command":"git diff origin/main"}'), ($1,2,'tool','result ok')`, runID)
	for _, kind := range []string{"web", ""} {
		if m := missing(kind); len(m) != 1 {
			t.Errorf("a project of kind %q keeps asking for a read of a tool server: %v", kind, m)
		}
	}
	x(`DELETE FROM ao.log_lines WHERE run_id=$1`, runID)
	x(`INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy, require_tools, keeps) VALUES ('site','http','http://z/mcp','gateway_allowlist','{}',false) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING`)
	x(`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status) VALUES ($1,'site','read_page','read',true,'ok')`, runID)
	for _, kind := range []string{"files", "web", ""} {
		if m := missing(kind); len(m) != 0 {
			t.Errorf("a real read of a tool server is a look in a project of kind %q too: %v", kind, m)
		}
	}
	// the words the reviewer is told follow the same rule
	brief := func(kind string) string { return evidence.Brief([]*graph.Node{gate}, "n7", kind) }
	if b := brief("files"); strings.Contains(b, "read-other") || !strings.Contains(b, "[own-check]") {
		t.Errorf("a files project's reviewer is told to read a tool server it does not have:\n%s", b)
	}
	if b := brief("web"); !strings.Contains(b, "[read-other:project_memory]") {
		t.Errorf("a web project's reviewer is told to read the target:\n%s", b)
	}
}

// The build gate's "Reviewer ran the checks itself" (artifact_or_step) is met by a file of the run's own or a step that did real work: the same own look as the files project's reviewer (OwnLookIn). Any tool
// line used to count: a bare `Bash true`, a failed command, a read of /inbox, the result call itself.
func TestTheStepHalfOfArtifactOrStepIsAnOwnLook(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "k-art-step", "ro", "", 905)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID)
	gate := &graph.Node{ID: "n7", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "reviewer_check", Label: "Reviewer ran the checks itself", Required: true, Check: json.RawMessage(`{"artifact_or_step":true}`)}}
	missing := func() []string {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, runID)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	set := func(lines []string) {
		x(`DELETE FROM ao.log_lines WHERE run_id=$1`, runID)
		for i, l := range lines {
			x(`INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,$2,'tool',$3)`, runID, i+1, l)
		}
	}
	for name, lines := range map[string][]string{
		"no tool line":           nil,
		"a read of the inbox":    {`Read {"file_path":"/inbox/ready.md"}`, "result ok"},
		"a command that failed":  {`Bash {"command":"git diff"}`, "result failed"},
		"the result call itself": {`mcp__ao__submit_result {"verdict":"pass"}`, "result ok"},
		"a command with no end":  {`Bash true`},
		"a read that climbs out": {`Read {"file_path":"/work/../etc/passwd"}`, "result ok"},
	} {
		set(lines)
		if m := missing(); len(m) != 1 {
			t.Errorf("%s is not a step that did real work: %v", name, m)
		}
	}
	for name, lines := range map[string][]string{
		"a command that ended ok": {`Bash {"command":"go test ./pkg/x"}`, "result ok"},
		"a read under /work":      {`Read {"file_path":"/work/main.go"}`, "result ok"},
	} {
		set(lines)
		if m := missing(); len(m) != 0 {
			t.Errorf("%s is a step that did real work: %v", name, m)
		}
	}
	set([]string{`Bash true`})
	var aid int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES (repeat('a',64),'check.txt','text/plain',4) RETURNING id`).Scan(&aid); err != nil {
		t.Fatal(err)
	}
	x(`INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'reviewer_check','checks',$3,(SELECT id FROM ao.actors WHERE name='system'))`, cardID, runID, aid)
	if m := missing(); len(m) != 0 {
		t.Errorf("a file of the run's own is still evidence on its own: %v", m)
	}
}
