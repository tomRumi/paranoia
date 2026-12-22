package proof

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The rule is a table of kinds. Nothing is judged without a database here: the kinds that need none.
func TestEachKindSaysInWordsWhatItIs(t *testing.T) {
	ctx := context.Background()
	r, _ := Check(ctx, nil, 1, Parse([]byte(`{}`)), nil)
	if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "declares no evidence kind") || !strings.Contains(r.Missing[0], "the owner sets it in the project's settings") {
		t.Errorf("nothing declared: a pass is refused in words, it is not a pass on the tester's word: %+v", r)
	}
	for _, k := range []string{"cli", "library", "api"} {
		r, _ := Check(ctx, nil, 1, Parse([]byte(`{"kind":"`+k+`"}`)), nil)
		if len(r.Missing) != 1 || !strings.Contains(r.Missing[0], k) || !strings.Contains(r.Missing[0], "not built yet") {
			t.Errorf("%s: %+v", k, r)
		}
	}
	if r, _ := Check(ctx, nil, 1, Parse([]byte(`{"kind":"fax"}`)), nil); len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "not a kind") {
		t.Errorf("an unknown kind is refused in words: %+v", r)
	}
	if r, _ := Check(ctx, nil, 1, Parse([]byte(`{"kind":"web"}`)), nil); len(r.Missing) != 1 || !strings.Contains(r.Missing[0], "evidence.url") {
		t.Errorf("web without an address is refused in words: %+v", r)
	}
	if !strings.Contains(Brief(Parse([]byte(`{}`)), nil), "no evidence kind") {
		t.Error("the tester is told when no kind is declared")
	}
}

// A declaration that cannot judge any pass is a configuration problem of the project, said once in the owner's words (readiness and the refused submit read the same sentence): what is wrong,
// where to set it. A declaration that can judge has none, and a refusal that is the run's own work (files not shown yet) is not one.
func TestADeclarationThatCannotJudgeHasOneSentenceForTheOwner(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{`{}`, "declares no evidence kind"},
		{`{"kind":""}`, "declares no evidence kind"},
		{`{"kind":"fax"}`, `"fax"`},
		{`{"kind":"cli"}`, "not built yet"},
		{`{"kind":"web"}`, "site address"},
	} {
		s := Unjudgeable(Parse([]byte(c.raw)))
		if !strings.Contains(s, c.want) || !strings.Contains(s, "project's settings") || !strings.Contains(s, "Evidence") {
			t.Errorf("%s: %q", c.raw, s)
		}
		if r, _ := Check(context.Background(), nil, 1, Parse([]byte(c.raw)), nil); r.Owner != s {
			t.Errorf("%s: the refusal's owner sentence %q is not the readiness one %q", c.raw, r.Owner, s)
		}
	}
	for _, raw := range []string{`{"kind":"files"}`, `{"kind":"web","url":"http://x"}`} {
		if s := Unjudgeable(Parse([]byte(raw))); s != "" {
			t.Errorf("%s can judge, yet: %q", raw, s)
		}
	}
}

// A tester's pass after the publish: main equals the branch, so the product's newest record of the run is "no change". The change the pass rests on is the one that was published (evidence.Published),
// and a card that was never published still has none. Needs the database: NOT SEEN on the Mac.
func TestAPassAfterThePublishRestsOnThePublishedChange(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	build, cardID, err := dbtest.InsertRun(ctx, pool, "k-build", "rw", "", 904)
	if err != nil {
		t.Fatal(err)
	}
	// the published change is the one taken in the card's current placement: the build run's key names it
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':build' WHERE id=$2`, cardID, build); err != nil {
		t.Fatal(err)
	}
	live, err := newRun(ctx, pool, "k-live", cardID)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.log_lines(run_id, seq, kind, text) VALUES ($1,1,'tool','shell {"cmd":"./check.sh"}'), ($1,2,'tool','result ok')`, live)
	record := func(run int64, body string) {
		x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) VALUES ($1,$2,'branch_diff','Changed files',$3,(SELECT id FROM ao.actors WHERE name='system'))`, cardID, run, body)
	}
	refused := func() bool {
		m, err := filesMissing(ctx, pool, live)
		if err != nil {
			t.Fatal(err)
		}
		return len(m) > 0 && strings.Contains(m[0], "changes no file")
	}
	record(build, "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -0,0 +1 @@\n+x\n")
	record(live, evidence.NoChange("card/X-1"))
	if !refused() {
		t.Fatal("a branch equal to main, with no publish of this card, was not refused")
	}
	x(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) SELECT 'k:publish','publish','verify_first','done',project_id,id FROM ao.cards WHERE id=$1`, cardID)
	if refused() {
		t.Fatal("a pass after the publish was refused though the card's change was published")
	}
}

// newRun is a second run of the card, for the check after the publish.
func newRun(ctx context.Context, pool *pgxpool.Pool, key string, card int64) (id int64, err error) {
	err = pool.QueryRow(ctx, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT $1, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, 'ro', agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, $1
		FROM ao.runs WHERE card_id=$2 ORDER BY id LIMIT 1 RETURNING id`, key, card).Scan(&id)
	return
}
