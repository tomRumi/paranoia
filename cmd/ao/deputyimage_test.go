package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// standInBuilder writes the row a started build leaves; the test ends it.
type standInBuilder struct {
	db  *pgxpool.Pool
	log string
}

func (b *standInBuilder) Start(ctx context.Context, project, by int64) (id int64, err error) {
	err = b.db.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,minutes,memory,cpus,pids,disk_gib,created_by)
		SELECT $1,id,'localhost/ao-x',5,'1g',1,100,1,$2 FROM ao.project_image_versions WHERE project_id=$1 ORDER BY version DESC LIMIT 1 RETURNING id`, project, by).Scan(&id)
	return
}
func (b *standInBuilder) Log(int64, int64) string { return b.log }

// PAR-54 A5: after three of the deputy-owner's builds in a row without success it saves and builds no more, until a person saves a recipe or builds.
func TestTheDeputysImageBuildsStopAfterThreeWithoutSuccess(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var project, deputy, person int64
	if err := pool.QueryRow(ctx, `SELECT (SELECT id FROM ao.projects WHERE slug='demo'), (SELECT id FROM ao.actors WHERE name='deputy-owner' AND kind='agent'), 0`).Scan(&project, &deputy, &person); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','a-person') RETURNING id`).Scan(&person); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	b := &standInBuilder{db: pool}
	d := deputyImages{DB: pool, Run: b}
	refusal := func(err error, code int, words string) {
		t.Helper()
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != code || !strings.Contains(ref.Text, words) {
			t.Errorf("want a %d with %q, got %v", code, words, err)
		}
	}

	st, err := d.Recipe(ctx, "demo")
	if err != nil || st.Recipe.Base != 0 || st.Recipe.Stack == "" || len(st.Recipe.BuildHosts)+len(st.Recipe.BaseImages) != 0 || st.Build != nil {
		t.Fatalf("a project with no saved recipe: %+v %v", st, err)
	}
	save := func(n int) (actions.ImageSaved, error) {
		rc := st.Recipe
		rc.OwnPart = st.Recipe.OwnPart + fmt.Sprintf("RUN echo %d\n", n) // under the FROM line the read gave
		cur, err := d.Recipe(ctx, "demo")
		if err != nil {
			t.Fatal(err)
		}
		rc.Base = cur.Recipe.Base
		return d.SaveAndBuild(ctx, deputy, "demo", rc)
	}
	end := func(id int64, status string) {
		t.Helper()
		exec(`UPDATE ao.project_image_builds SET status=$2, image_digest=CASE WHEN $2='ok' THEN 'sha256:'||id END, reason=CASE WHEN $2='failed' THEN 'no such package' END, ended_at=now() WHERE id=$1`, id, status)
	}

	first, err := save(1)
	if err != nil || first.Version != 1 || first.Status != "running" {
		t.Fatalf("the first save: %+v %v", first, err)
	}
	_, err = d.SaveAndBuild(ctx, deputy, "demo", st.Recipe) // Base 0 again: saved meanwhile
	refusal(err, 409, "at version 1, not 0")
	token := "ghp_" + strings.Repeat("a", 36)
	b.log = strings.Repeat("a line of the build\n", 400) + "password=" + token + "\nE: Unable to locate package pytest\n"
	end(first.Build, "failed")
	got, err := d.Recipe(ctx, "demo")
	if err != nil || got.Build == nil || got.Build.Status != "failed" || !strings.HasSuffix(got.LogEnd, "locate package pytest") || strings.Contains(got.LogEnd, token) || len(got.LogEnd) > 4000 || !strings.HasPrefix(got.LogEnd, "a line") {
		t.Errorf("the failed build as it is read: %v, %+v, log of %d bytes", err, got.Build, len(got.LogEnd))
	}

	// the second ends ok, but a card still ends on a missing program on its image: it counts too
	second, err := save(2)
	if err != nil {
		t.Fatal(err)
	}
	end(second.Build, "ok")
	run, _, err := dbtest.InsertRun(ctx, pool, "img-1", "rw", "", 94)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE ao.runs SET status='failed', fail_tag='INFRA', reason=$2, image_digest='sha256:'||$3::bigint, ended_at=now(), created_at=now() WHERE id=$1`, run, store.MissingProgramRun+"pytest", second.Build)
	third, err := save(3)
	if err != nil {
		t.Fatalf("the third try: %v", err)
	}
	end(third.Build, "failed")

	_, err = save(4)
	refusal(err, 409, "The owner is next: /projects/demo/environment/image")
	_, err = d.Rebuild(ctx, deputy, "demo")
	refusal(err, 409, "did not succeed")
	if cur, err := d.Recipe(ctx, "demo"); err != nil || cur.Recipe.Base != 3 {
		t.Errorf("a refused fourth try saved its recipe: version %d %v", cur.Recipe.Base, err)
	}

	// a person's build starts the count again
	id, err := b.Start(ctx, project, person)
	if err != nil {
		t.Fatal(err)
	}
	end(id, "failed")
	if _, err := d.Rebuild(ctx, deputy, "demo"); err != nil {
		t.Errorf("after a person's build: %v", err)
	}
}

// An instance that cannot build saves no recipe either; the system project has no image to read.
func TestTheDeputysImageActionsWithoutABuilder(t *testing.T) {
	ctx := context.Background()
	d := newDeputyImages(nil, nil)
	var ref contract.Refusal
	if _, err := d.SaveAndBuild(ctx, 1, "demo", actions.ImageRecipe{}); !errors.As(err, &ref) || ref.Code != 503 {
		t.Errorf("no walls: %v", err)
	}
	if got := buildLogEnd(d.Run, 1); got != "" {
		t.Errorf("no walls, a log: %q", got)
	}
}
