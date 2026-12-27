package imagebuild

import (
	"context"
	"strings"
	"testing"
)

// A restored server has the database and none of the built images: the one with a recipe is built again from the newest one and pinned, one with none is only named, and a second
// pass has nothing to do.
func TestAMissingImageIsBuiltAgainAndOneWithoutARecipeIsNamed(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.save(t, "FROM "+baseAlp+"\nRUN true\n")
	first, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	f.end(first, "0")
	f.r.Reconcile(ctx)
	if f.pin(t) != first {
		t.Fatal("the first build is not pinned")
	}
	f.save(t, "FROM "+baseAlp+"\nRUN echo newest\n")

	gone := true
	present := func(_ context.Context, ref string) (bool, error) {
		if strings.HasPrefix(ref, "localhost/ao-project-other") { // nothing can bring this one back
			return false, nil
		}
		return !gone || !strings.HasPrefix(ref, "localhost/ao-project-"), nil
	}
	var other int64
	if err := f.pool.QueryRow(ctx, `SELECT e.project_id FROM ao.envs e WHERE e.kind='project' AND e.project_id<>$1 ORDER BY e.project_id LIMIT 1`, f.project).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE ao.env_versions SET image_ref='localhost/ao-project-other', image_digest=$2 WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`, other, "sha256:"+d64); err != nil {
		t.Fatal(err)
	}
	lost, err := f.r.Missing(ctx, present)
	if err != nil || len(lost) != 2 {
		t.Fatalf("missing %+v, %v", lost, err)
	}
	for _, l := range lost {
		if l.Build != (l.Project == f.project) {
			t.Errorf("%+v", l)
		}
	}
	var second int64
	var said []string
	tick := func(context.Context) error {
		f.pool.QueryRow(ctx, `SELECT max(id) FROM ao.project_image_builds`).Scan(&second)
		f.end(second, "0")
		f.r.Reconcile(ctx)
		gone = false
		return nil
	}
	if err := f.r.Rebuild(ctx, f.owner, present, tick, func(s string) { said = append(said, s) }); err != nil {
		t.Fatal(err, said)
	}
	var file string
	f.pool.QueryRow(ctx, `SELECT v.containerfile FROM ao.project_image_builds b JOIN ao.project_image_versions v ON v.id=b.version_id WHERE b.id=$1`, second).Scan(&file)
	if second == first || f.pin(t) != second || !strings.Contains(file, "newest") {
		t.Errorf("pinned %d after %d and %d, recipe %q", f.pin(t), first, second, file)
	}
	if all := strings.Join(said, "\n"); !strings.Contains(all, "has no recipe") {
		t.Errorf("said %q", all)
	}
	opened := len(f.net.opened)
	gone = false
	if err := f.r.Rebuild(ctx, f.owner, present, tick, func(string) {}); err != nil || len(f.net.opened) != opened {
		t.Errorf("a second pass built: %v", err)
	}
}

// A build that fails is named with its reason and the pass says so; the command can be run again.
func TestAFailedRebuildIsSaid(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.save(t, "FROM "+baseAlp+"\nRUN true\n")
	first, _ := f.r.Start(ctx, f.project, f.owner)
	f.end(first, "0")
	f.r.Reconcile(ctx)
	present := func(_ context.Context, ref string) (bool, error) {
		return !strings.HasPrefix(ref, "localhost/ao-project-"), nil
	}
	var said []string
	err := f.r.Rebuild(ctx, f.owner, present, func(context.Context) error {
		var id int64
		f.pool.QueryRow(ctx, `SELECT max(id) FROM ao.project_image_builds`).Scan(&id)
		f.end(id, "1")
		f.r.Reconcile(ctx)
		return nil
	}, func(s string) { said = append(said, s) })
	if err == nil || !strings.Contains(strings.Join(said, "\n"), "exited with 1") || f.pin(t) != first {
		t.Errorf("%v %q", err, said)
	}
}

// A project that uses a stack's image as it is, in settings somebody saved, does not follow the template's new image: it gets that stack as its recipe and is built.
func TestAProjectOnAStacksOwnImageIsBuiltFromThatStack(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	stack, err := f.r.StartStack(ctx, DefaultStack, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	f.end(stack, "0")
	f.r.Reconcile(ctx)
	ref, digest, err := EnvImage(ctx, f.pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE ao.env_versions SET image_ref=$2, image_digest=$3, note='saved by a person' WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`, f.project, ref, digest); err != nil {
		t.Fatal(err)
	}
	built := map[string]bool{}
	present := func(_ context.Context, ref string) (bool, error) {
		return !strings.HasPrefix(ref, "localhost/ao-stack-") && !strings.HasPrefix(ref, "localhost/ao-project-") || built[ref], nil
	}
	tick := func(context.Context) error {
		var id int64
		var ref string
		f.pool.QueryRow(ctx, `SELECT max(id) FROM ao.project_image_builds`).Scan(&id)
		f.end(id, "0")
		f.r.Reconcile(ctx)
		if err := f.pool.QueryRow(ctx, `SELECT image_ref||'@'||image_digest FROM ao.project_image_builds WHERE id=$1`, id).Scan(&ref); err != nil {
			return err
		}
		built[ref] = true
		return nil
	}
	var said []string
	if err := f.r.Rebuild(ctx, f.owner, present, tick, func(s string) { said = append(said, s) }); err != nil {
		t.Fatal(err, said)
	}
	now, _, err := EnvImage(ctx, f.pool, f.project)
	if err != nil || !strings.HasPrefix(now, "localhost/ao-project-") {
		t.Errorf("the project's image is %q, %v; said %q", now, err, said)
	}
	vers, err := Versions(ctx, f.pool, f.project)
	if err != nil || len(vers) != 1 || vers[0].Stack != DefaultStack {
		t.Errorf("recipe %+v, %v", vers, err)
	}
	if lost, err := f.r.Missing(ctx, present); err != nil || len(lost) != 0 {
		t.Errorf("still missing %+v, %v", lost, err)
	}
}
