package store_test

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// NewEnvVersion is the one later-version insert: a nil field is copied from the current version, a set one replaces it; the digest is copied only while the image stays the
// same; the env's current version moves to the new one.
func TestNewEnvVersionCopiesWhatItIsNotTold(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, env int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.envs(name,kind) VALUES ('e','retired') RETURNING id`).Scan(&env)
	if _, err := pool.Exec(ctx, `WITH v AS (INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,tools,egress,memory,pids,browser,note,created_by)
		VALUES ($1,1,'img:a','sha256:a','["git"]','[{"host":"h.example","allowed_in":"ro"}]','2g',256,true,'first',$2) RETURNING id) UPDATE ao.envs SET current_version_id=v.id FROM v WHERE ao.envs.id=$1`, env, actor); err != nil {
		t.Fatal(err)
	}
	now := func() (ver int, img, dig, tools, egress, mem, note string, pids int, browser bool) {
		pool.QueryRow(ctx, `SELECT ev.version, ev.image_ref, coalesce(ev.image_digest,''), ev.tools::text, ev.egress::text, ev.memory, ev.note, ev.pids, ev.browser
			FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, env).Scan(&ver, &img, &dig, &tools, &egress, &mem, &note, &pids, &browser)
		return
	}
	mem := "4g"
	if v, err := store.NewEnvVersion(ctx, pool, env, actor, store.EnvChange{Memory: &mem, Note: "more memory"}); err != nil || v != 2 {
		t.Fatalf("v%d %v", v, err)
	}
	if ver, img, dig, tools, egress, m, note, pids, browser := now(); ver != 2 || img != "img:a" || dig != "sha256:a" || tools != `["git"]` || !strings.Contains(egress, "h.example") || m != "4g" || note != "more memory" || pids != 256 || !browser {
		t.Errorf("a memory change: v%d %s@%s tools %s egress %s mem %s %q pids %d browser %v", ver, img, dig, tools, egress, m, note, pids, browser)
	}
	img := "img:b"
	store.NewEnvVersion(ctx, pool, env, actor, store.EnvChange{Image: &img})
	if _, i, dig, _, _, _, _, _, _ := now(); i != "img:b" || dig != "" {
		t.Errorf("a new image without a digest keeps the old digest: %s@%s", i, dig)
	}
	dg, off := "sha256:b", false
	store.NewEnvVersion(ctx, pool, env, actor, store.EnvChange{Image: &img, Digest: &dg, Tools: []string{}, Browser: &off})
	if ver, i, dig, tools, _, _, _, _, browser := now(); ver != 4 || i != "img:b" || dig != "sha256:b" || tools != "[]" || browser {
		t.Errorf("an image pin: v%d %s@%s tools %s browser %v", ver, i, dig, tools, browser)
	}
}

// Real run 3 (problem 2): the install queues the template's image build and does not wait for it (ops/deploy.sh template_image), so a project made in the first minutes copies the
// template's version 1, the placeholder alpine, and kept it when the build finished and the template moved to the runtime stack. A project env that is still the untouched copy of the template
// follows the template's image when it changes; one whose image or version the owner made is left alone.
func TestAProjectMadeBeforeTheTemplatesImageBuildFollowsTheTemplateWhenItLands(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var sys int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	dbtest.NewProject(t, ctx, pool, "early")  // made while the template is still the placeholder
	dbtest.NewProject(t, ctx, pool, "chosen") // its owner pinned an image of their own
	var chosen int64
	pool.QueryRow(ctx, `SELECT id FROM ao.envs WHERE name='chosen'`).Scan(&chosen)
	own, ownDig := "localhost/own:1", "sha256:"+strings.Repeat("c", 64)
	if _, err := store.NewEnvVersion(ctx, pool, chosen, sys, store.EnvChange{Image: &own, Digest: &ownDig, Note: "owner's image"}); err != nil {
		t.Fatal(err)
	}
	cur := func(env string) (ver int, img, dig string) {
		pool.QueryRow(ctx, `SELECT ev.version, ev.image_ref, coalesce(ev.image_digest,'') FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.name=$1`, env).Scan(&ver, &img, &dig)
		return
	}
	_, placeholder, _ := cur("template")
	var build int64
	dig := "sha256:" + strings.Repeat("a", 64)
	if err := pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,image_digest,minutes,memory,cpus,pids,disk_gib,created_by,stack,stack_sha,status,ended_at,tools,browser)
		VALUES (NULL,NULL,'localhost/ao-stack-runtime:1',$1,5,'1g',1,100,1,$2,'runtime','sha','ok',now(),'["git"]',false) RETURNING id`, dig, sys).Scan(&build); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PinStackImage(ctx, pool, build, sys, "stack image build"); err != nil {
		t.Fatal(err)
	}
	if v, img, d := cur("template"); v != 2 || img != "localhost/ao-stack-runtime:1" || d != dig {
		t.Fatalf("the template is the test's premise: v%d %s@%s", v, img, d)
	}
	if v, img, d := cur("early"); img != "localhost/ao-stack-runtime:1" || d != dig || v != 2 {
		t.Errorf("a project made before the build landed must follow the template (was %q): v%d %s@%s", placeholder, v, img, d)
	}
	if v, img, d := cur("chosen"); img != own || d != ownDig || v != 2 {
		t.Errorf("a project whose owner chose an image keeps it: v%d %s@%s", v, img, d)
	}
	// and a project made after the build is a copy of the template as it is (version 1)
	dbtest.NewProject(t, ctx, pool, "late")
	if v, img, _ := cur("late"); v != 1 || img != "localhost/ao-stack-runtime:1" {
		t.Errorf("a project made after the build: v%d %s", v, img)
	}
}
