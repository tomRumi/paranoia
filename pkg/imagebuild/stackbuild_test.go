package imagebuild

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/envimage"
	"agent_orchestrator/pkg/store"
)

// --- with a database (CI box): a stacked recipe is built as the stack plus the project's part, records its stack, and is rebuilt on a newer stack only when the owner presses
// Build; a stack build alone becomes the template environment's image, queued once ---

// runtimeImages: the harnesses need bash and jq (as ops/harness-stage.sh's manifests say), and every image built resolves to one digest.
func (f *fixture) runtimeImages() {
	f.pool.Exec(context.Background(), `UPDATE ao.harness_versions SET manifest = manifest || '{"needs":["bash","jq"]}'`)
	f.r.Resolve = func(_ context.Context, image string) (envimage.Info, error) {
		return envimage.Info{Ref: strings.Split(image, ":")[0], Digest: "sha256:" + d64}, nil
	}
}

func (f *fixture) plan(t *testing.T, id int64) (Plan, string) {
	raw, err := os.ReadFile(filepath.Join(f.r.dir(id), "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p Plan
	json.Unmarshal(raw, &p)
	file, _ := os.ReadFile(filepath.Join(f.r.dir(id), "work", "Containerfile"))
	return p, string(file)
}

func TestAStackedBuildComposesAndRecordsItsStack(t *testing.T) {
	f := newFixture(t)
	f.runtimeImages()
	ctx := context.Background()
	rt, _ := StackNamed("runtime")
	if _, err := Save(ctx, f.pool, f.project, f.owner, Recipe{Stack: "runtime", File: "FROM stack\nRUN true\n"}, nil); err != nil {
		t.Fatal(err)
	}
	b1, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	p, file := f.plan(t, b1)
	if !slices.Equal(p.Bases, rt.Bases) || !strings.Contains(file, "FROM runtime AS stack\n# the project's part\nFROM stack\nRUN true") || !strings.HasPrefix(p.Ref, "localhost/ao-project-") {
		t.Fatalf("the build is not the stack plus the part: bases %v ref %s\n%s", p.Bases, p.Ref, file)
	}
	f.end(b1, "0")
	f.r.Reconcile(ctx)
	pin, ok, _ := Pinned(ctx, f.pool, f.project)
	if !ok || pin.BuildID != b1 || pin.Stack != "runtime" || pin.StackSHA != rt.SHA || pin.StackChanged() {
		t.Fatalf("the pin of a stacked build: %+v %v", pin, ok)
	}
	if c, err := CheckOf(ctx, f.pool, "sha256:"+d64); err != nil || c == nil || !slices.Equal(c.Probed, []string{"bash", "jq"}) || len(c.Missing) != 0 {
		t.Fatalf("the build's smoke start records what the image was asked and found: %+v %v", c, err)
	}
	// a release that changed the stack: the page says so, and a Build is of a new version that says why
	f.pool.Exec(ctx, `UPDATE ao.project_image_builds SET stack_sha='older' WHERE id=$1`, b1)
	f.pool.Exec(ctx, `UPDATE ao.project_image_versions SET stack_sha='older', sha=$2 WHERE project_id=$1`, f.project, store.ImageRecipeSHA("runtime", "older", "FROM stack\nRUN true\n", nil, nil))
	if pin, _, _ := Pinned(ctx, f.pool, f.project); !pin.StackChanged() {
		t.Fatal("a pin built on an older stack text does not say the stack is newer")
	}
	b2, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	vers, _ := Versions(ctx, f.pool, f.project)
	if len(vers) != 2 || vers[0].StackSHA != rt.SHA || !strings.Contains(vers[0].Note, "stack changed") || vers[0].Containerfile != vers[1].Containerfile {
		t.Fatalf("the build on the newer stack is not a new version that says so: %+v", vers)
	}
	if got, _ := One(ctx, f.pool, f.project, b2); got.Version != 2 || got.StackSHA != rt.SHA {
		t.Fatalf("build %d: %+v", b2, got)
	}
}

func TestAStackBuildBecomesTheTemplateImageOnce(t *testing.T) {
	f := newFixture(t)
	f.runtimeImages()
	ctx := context.Background()
	if why, _ := TemplateBuilt(ctx, f.pool, DefaultStack); !strings.Contains(why, "not checked") {
		t.Fatalf("a template never checked is left as it is: %q", why)
	}
	// `ao image template-build` checks the template's image first: a fresh install's alpine has no bash, no jq
	ref, digest, err := EnvImage(ctx, f.pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.lacks = []string{"bash", "jq"}
	if got, err := f.r.checker().Check(ctx, ref, digest); err != nil || !slices.Equal(got.Missing, []string{"bash", "jq"}) {
		t.Fatalf("the check of alpine: %+v %v", got, err)
	}
	f.lacks = nil
	if why, err := TemplateBuilt(ctx, f.pool, DefaultStack); err != nil || why != "" {
		t.Fatalf("a fresh template (alpine, checked without bash and jq) needs its build: %q %v", why, err)
	}
	id, err := f.r.StartStack(ctx, DefaultStack, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.StartStack(ctx, DefaultStack, f.owner); err == nil || !strings.Contains(err.Error(), "the runtime stack is running") {
		t.Fatalf("a second stack build while one runs: %v", err)
	}
	if why, _ := TemplateBuilt(ctx, f.pool, DefaultStack); !strings.Contains(why, "running") {
		t.Fatalf("while it runs: %q", why)
	}
	p, file := f.plan(t, id)
	if !strings.HasPrefix(p.Ref, "localhost/ao-stack-runtime:") || !strings.HasSuffix(file, EmptyPart) {
		t.Fatalf("stack build %s:\n%s", p.Ref, file)
	}
	if bs, _ := Builds(ctx, f.pool, f.project, 10); len(bs) != 0 {
		t.Fatalf("a stack build shows among the project's builds: %+v", bs)
	}
	f.end(id, "0")
	f.r.Reconcile(ctx)
	ref, _, _ = EnvImage(ctx, f.pool, 0)
	if !strings.HasPrefix(ref, "localhost/ao-stack-runtime") {
		t.Fatalf("the template after its stack build: %s", ref)
	}
	if why, _ := TemplateBuilt(ctx, f.pool, DefaultStack); !strings.Contains(why, "has everything the installed harnesses need") {
		t.Fatalf("after the build: %q", why)
	}
	// a template set by hand to an image with no label that has what the harnesses need (production's localhost/ao-env) is left alone
	f.pool.Exec(ctx, `DELETE FROM ao.project_image_builds WHERE project_id IS NULL`)
	if why, _ := TemplateBuilt(ctx, f.pool, DefaultStack); !strings.Contains(why, "has everything") {
		t.Fatalf("a template that has what the harnesses need: %q", why)
	}
}
