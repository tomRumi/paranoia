package store_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A project is told only of the build of its own stack: a failed build of another template stack is not its image's cause. A project with no saved recipe stands on the
// template's runtime stack; one whose newest recipe is on a stack stands on that; one with a whole Containerfile of its own on none.
func TestImageBuildNamesOnlyTheProjectsOwnStack(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var proj, sys int64
	var slug string
	pool.QueryRow(ctx, `SELECT id, slug FROM ao.projects ORDER BY id LIMIT 1`).Scan(&proj, &slug)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	failStack := func(stack string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,minutes,memory,cpus,pids,disk_gib,created_by,stack,stack_sha,status,reason,ended_at)
			VALUES (NULL,NULL,'localhost/ao-stack-'||$1,5,'1g',1,100,1,$2,$1,'sha','failed','no disk',now()) RETURNING id`, stack, sys).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	blamedWith := func(status string) int64 {
		b, err := store.UnitOfWork{DB: pool}.Read().Environments().ImageBuild(ctx, slug)
		if err != nil {
			t.Fatal(err)
		}
		if b == nil {
			return 0
		}
		if b.Status != status {
			t.Fatalf("build %d is %q, want %q", b.ID, b.Status, status)
		}
		return b.ID
	}
	blamed := func() int64 { return blamedWith("failed") }
	other := failStack("browser")
	if got := blamed(); got != 0 {
		t.Fatalf("a failed build of the browser stack (%d) is blamed on a project standing on the runtime stack: %d", other, got)
	}
	own := failStack("runtime")
	if got := blamed(); got != own {
		t.Fatalf("the failed build of the project's own stack (%d) is not the one named: %d", own, got)
	}
	// a newest recipe on the browser stack: that stack's failure is the project's, the runtime's is not
	pool.Exec(ctx, `INSERT INTO ao.project_image_versions(project_id,version,containerfile,build_hosts,bases,sha,note,created_by,stack,stack_sha) VALUES ($1,1,'','{}','{}','s1','n',$2,'browser','sha')`, proj, sys)
	if got := blamed(); got != other {
		t.Fatalf("a project whose recipe is on the browser stack is blamed %d, not %d", got, other)
	}
	// a whole Containerfile of its own: no stack build is its cause
	pool.Exec(ctx, `INSERT INTO ao.project_image_versions(project_id,version,containerfile,build_hosts,bases,sha,note,created_by) VALUES ($1,2,'FROM x','{}','{}','s2','n',$2)`, proj, sys)
	if got := blamed(); got != 0 {
		t.Fatalf("a project with its own Containerfile is blamed a stack build: %d", got)
	}
	// a build that is still running is the project's own cause too, with its state: the page says the image is on its way
	pool.Exec(ctx, `DELETE FROM ao.project_image_versions WHERE project_id=$1`, proj)
	var running int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,minutes,memory,cpus,pids,disk_gib,created_by,stack,stack_sha,status)
		VALUES (NULL,NULL,'localhost/ao-stack-runtime',5,'1g',1,100,1,$1,'runtime','sha','running') RETURNING id`, sys).Scan(&running); err != nil {
		t.Fatal(err)
	}
	if got := blamedWith("running"); got != running {
		t.Fatalf("the running build of the project's stack (%d) is not the one named: %d", running, got)
	}
}
