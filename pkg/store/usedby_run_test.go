package store_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// An environment version a live run started from still hands its files out (the broker re-reads runs.env_version_id, filesStillGranted): UsedBy counts it while the run lives,
// even after the environment moved on to a version without the file; once the run ends, nothing does.
func TestUsedByCountsTheVersionALiveRunStartedFrom(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var ref int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind) VALUES ('projects/demo/gh/value','projects/demo/gh','value','file') RETURNING id`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "R-usedby", "rw", "", 9001)
	if err != nil {
		t.Fatal(err)
	}
	// the run's version lists the file; the environment's current version is another one that does not
	x(`UPDATE ao.env_versions SET secrets=jsonb_build_array(jsonb_build_object('secret_ref_id',$1::bigint,'file_name','gh','in_ro',false)) WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$2)`, ref, run)
	x(`WITH v AS (INSERT INTO ao.env_versions(env_id,version,image_ref,created_by) SELECT env_id, version+1000, image_ref, created_by FROM ao.env_versions WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$1) RETURNING id, env_id)
		UPDATE ao.envs SET current_version_id=(SELECT id FROM v) WHERE id=(SELECT env_id FROM v)`, run)
	repo := store.UnitOfWork{DB: pool}.Read().Credentials()
	c := integrations.Credential{ID: ref, Name: "projects/demo/gh/value"}
	got, err := repo.UsedBy(ctx, []integrations.Credential{c})
	if err != nil || len(got[ref]) != 1 || got[ref][0].Kind != integrations.UseLiveRun || got[ref][0].Href == "" {
		t.Fatalf("a live run's version: %v %+v", err, got)
	}
	x(`UPDATE ao.runs SET status='ok' WHERE id=$1`, run)
	if got, err := repo.UsedBy(ctx, []integrations.Credential{c}); err != nil || len(got[ref]) != 0 {
		t.Fatalf("an ended run's version still counts: %v %+v", err, got)
	}
}
