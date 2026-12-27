package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/imagebuild"
)

// Box test (at BOX OPEN, the first one; real podman, the real squid, the product's own walls, collector and Runner; never under ci.lock's suite). A build whose RUN step fetches a
// host that is not in the build's hosts is refused by the proxy, and the product says so from its own record (imagebuild.Refusals, which the build page prints as "Refused by the
// proxy: <host> is not in this build's hosts (N times)"); a declared host goes through squid and is not a refusal.
//
// Set AO_BOX_IMAGEBUILD=1, AO_TEST_DSN, AO_HOLDER_IMAGE, AO_BUILDER_IMAGE (ops/pins.txt), AO_BOX_BASE (a declared base, by digest, with wget: IMG_ALPINE), AO_BOX_AO (a built ao binary), AO_SQUID and AO_NET_BASE
// as the app has them, and AO_BOX_OK_HOST (a host the box reaches over plain http, e.g. the one the box tests already use); AO_BOX_REFUSED_HOST defaults to refused.example.invalid.
func TestBoxABuildsRefusedHostShowsOnItsPage(t *testing.T) {
	if os.Getenv("AO_BOX_IMAGEBUILD") != "1" {
		t.Skip("box test: set AO_BOX_IMAGEBUILD=1 (and see the comment for the rest)")
	}
	okHost, refused := os.Getenv("AO_BOX_OK_HOST"), os.Getenv("AO_BOX_REFUSED_HOST")
	base := os.Getenv("AO_BOX_BASE")
	if okHost == "" || base == "" {
		t.Fatal("AO_BOX_OK_HOST and AO_BOX_BASE are required")
	}
	if refused == "" {
		refused = "refused.example.invalid"
	}
	ctx, pool := seeded(t, "ro", 995)
	w := newWalls(pool, t.TempDir(), "box")
	os.Setenv("AO_BUILD_DIR", t.TempDir())
	r := imageRunner(pool, w)
	if r == nil {
		t.Fatal("AO_HOLDER_IMAGE and AO_BUILDER_IMAGE are not set")
	}
	r.Job = []string{os.Getenv("AO_BOX_AO"), "imagebuild-job"} // the job is this program's subcommand; in a test binary os.Executable is the test binary, which would run the tests
	var proj, owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects ORDER BY id LIMIT 1`).Scan(&proj)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	never, _ := neverHosts(ctx, pool)
	recipe := "FROM " + base + "\nRUN wget -q -T10 -O /dev/null http://" + okHost + "/ ; true\nRUN wget -q -T10 -O /dev/null http://" + refused + "/ ; true\n"
	if _, err := imagebuild.Save(ctx, pool, proj, owner, imagebuild.Recipe{File: recipe, Hosts: []string{okHost}, Bases: []string{base}, Note: "box"}, never); err != nil {
		t.Fatal(err)
	}
	id, err := r.Start(ctx, proj, owner)
	if err != nil {
		t.Fatal(err)
	}
	var status string
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		r.Reconcile(ctx)
		pool.QueryRow(ctx, `SELECT status FROM ao.project_image_builds WHERE id=$1`, id).Scan(&status)
		if status != "running" {
			break
		}
	}
	if status != "ok" {
		t.Fatalf("the build is %q:\n%s", status, r.Log(id, 64<<10))
	}
	_, col := proxyLogOf(pool, w)
	if err := col.Once(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := imagebuild.Refusals(ctx, pool, id)
	if err != nil || len(got) != 1 || !strings.EqualFold(got[0].Host, refused) || got[0].N < 1 {
		t.Fatalf("refusals of the build: %v %v (want only %s)", got, err, refused)
	}
	var okReq, okRefused int
	pool.QueryRow(ctx, `SELECT coalesce(sum(requests),0), coalesce(sum(refused),0) FROM ao.egress_hosts WHERE build_id=$1 AND lower(host)=lower($2)`, id, okHost).Scan(&okReq, &okRefused)
	if okReq < 1 || okRefused != 0 {
		t.Fatalf("the declared host %s: %d requests, %d refused; want it through squid, not refused", okHost, okReq, okRefused)
	}
}

// Box test (AO_BOX_IMAGEBUILD=1, the same variables as above; AO_BOX_STACK picks the stack, default runtime). A recipe that starts from a shipped stack, with a part of the
// project's own, is built by the real builder behind the real wall as ONE Containerfile (stack + part), declares no base of its own, and its smoke start, the check read from
// the image itself, finds every command the harness glue needs (ops/harness-stage.sh) and records it by the image's digest (the readiness rule reads it). It logs the build's time and the image's size: the numbers of design v3 M4 §11 (disk, load).
func TestBoxAStackedBuildFindsWhatTheHarnessesNeed(t *testing.T) {
	if os.Getenv("AO_BOX_IMAGEBUILD") != "1" {
		t.Skip("box test: set AO_BOX_IMAGEBUILD=1 (and see TestBoxABuildsRefusedHostShowsOnItsPage for the rest)")
	}
	stack := envOr("AO_BOX_STACK", imagebuild.DefaultStack)
	ctx, pool := seeded(t, "ro", 996)
	w := newWalls(pool, t.TempDir(), "box")
	os.Setenv("AO_BUILD_DIR", t.TempDir())
	r := imageRunner(pool, w)
	if r == nil {
		t.Fatal("AO_HOLDER_IMAGE and AO_BUILDER_IMAGE are not set")
	}
	r.Job = []string{os.Getenv("AO_BOX_AO"), "imagebuild-job"}
	var proj, owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects ORDER BY id LIMIT 1`).Scan(&proj)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	never, _ := neverHosts(ctx, pool)
	pool.Exec(ctx, `UPDATE ao.settings SET value='3' WHERE key='image_build_disk_gib'`) // the runtime stack needs under 1 GiB; the default 20 is more than a test's temp disk may have free
	pool.Exec(ctx, `UPDATE ao.harness_versions SET manifest = manifest || '{"needs":["bash","jq","sed","timeout","mktemp","md5sum"]}'`)
	part := "FROM stack\nRUN jq --version && git --version && bash -c 'echo ok'\n"
	if _, err := imagebuild.Save(ctx, pool, proj, owner, imagebuild.Recipe{Stack: stack, File: part, Note: "box"}, never); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	id, err := r.Start(ctx, proj, owner)
	if err != nil {
		t.Fatal(err)
	}
	var status, ref string
	for deadline := time.Now().Add(30 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		r.Reconcile(ctx)
		pool.QueryRow(ctx, `SELECT status, image_ref FROM ao.project_image_builds WHERE id=$1`, id).Scan(&status, &ref)
		if status != "running" {
			break
		}
	}
	took := time.Since(start).Round(time.Second)
	t.Cleanup(func() { exec.Command(envOr("PODMAN", "podman"), "rmi", "--ignore", ref).Run() })
	if status != "ok" {
		t.Fatalf("the stacked build is %q after %s:\n%s", status, took, r.Log(id, 64<<10))
	}
	size, _ := exec.Command(envOr("PODMAN", "podman"), "image", "inspect", ref, "--format", "{{.Size}}").Output()
	t.Logf("stack %s + part: built in %s, image %s bytes", stack, took, strings.TrimSpace(string(size)))
	var stackSHA, digest string
	pool.QueryRow(ctx, `SELECT coalesce(stack_sha,''), coalesce(image_digest,'') FROM ao.project_image_builds WHERE id=$1`, id).Scan(&stackSHA, &digest)
	c, err := imagebuild.CheckOf(ctx, pool, digest)
	if s, _ := imagebuild.StackNamed(stack); err != nil || c == nil || len(c.Probed) != 6 || len(c.Missing) != 0 || stackSHA != s.SHA {
		t.Fatalf("the build's check %+v (%v) and its stack %q (want all 6 found, %s)", c, err, stackSHA, s.SHA)
	}
	// with its row gone the image and its folder are leftovers, in the words podman really lists them; dry: other tests' images are named too and none is removed
	pool.Exec(ctx, `DELETE FROM ao.project_image_builds WHERE id=$1`, id)
	left, err := r.Orphans(ctx, 0, true)
	if all := strings.Join(left, "\n"); err != nil || !strings.Contains(all, ref) || !strings.Contains(all, "build folder "+strconv.FormatInt(id, 10)) {
		t.Fatalf("the leftovers: %v\n%s", err, all)
	}
}
