package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// boxStub is podman as the record step asks it: every image is there, its digest made from its name, its repository name without the tag as podman's RepoDigests gives it.
const boxStub = `#!/bin/sh
[ "$1 $2" = "image inspect" ] || exit 1
case "$5" in
*RepoDigests*) printf '%s@sha256:%s\n' "${3%:*}" "$(printf %s "$3" | sha256sum | cut -c1-64)" ;;
*) echo '<no value>|<no value>' ;;
esac
`

type deputyEnv struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func (d deputyEnv) now() (ref, digest string, version int) {
	d.t.Helper()
	if err := d.pool.QueryRow(context.Background(), `SELECT ev.image_ref, coalesce(ev.image_digest,''), ev.version FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id
		JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.kind='system'`).Scan(&ref, &digest, &version); err != nil {
		d.t.Fatal(err)
	}
	return
}

// save writes the deputy env's next version as someone did: the owner in the GUI (a person's actor) or a command (the system's).
func (d deputyEnv) save(actor, note, image, memory string) {
	d.t.Helper()
	ctx := context.Background()
	var env, by int64
	if err := d.pool.QueryRow(ctx, `SELECT e.id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system'`).Scan(&env); err != nil {
		d.t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `INSERT INTO ao.actors(name,kind) VALUES ($1,'user') ON CONFLICT (name) DO UPDATE SET name=excluded.name RETURNING id`, actor).Scan(&by); err != nil {
		d.t.Fatal(err)
	}
	ch := store.EnvChange{Note: note}
	if image != "" {
		dig := "sha256:" + "0123456789012345678901234567890123456789012345678901234567890123"
		ch.Image, ch.Digest = &image, &dig
	}
	if memory != "" {
		ch.Memory = &memory
	}
	if _, err := store.NewEnvVersion(ctx, d.pool, env, by, ch); err != nil {
		d.t.Fatal(err)
	}
}

func freshInstall(t *testing.T) deputyEnv {
	ctx := context.Background()
	dsn := dbtest.New(t)
	stub := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(stub, []byte(boxStub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODMAN", stub)
	t.Setenv("AO_DSN", dsn)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	return deputyEnv{t, pool}
}

func record(t *testing.T, systemImage string) {
	t.Helper()
	if rc := recordImages(context.Background(), systemImage); rc != 0 {
		t.Fatalf("record: exit %d", rc)
	}
}

// After the first seed and the record step the deputy-owner's environment holds the release's image, a rerun changes nothing, and each later release image is followed, also after a
// save that left the image alone.
func TestTheDeputyEnvironmentFollowsTheReleasesImage(t *testing.T) {
	d := freshInstall(t)
	release, err := releaseSystemImage()
	if err != nil || release != "localhost/ao-tools-review:2" {
		t.Fatalf("the release's image: %q %v", release, err)
	}
	if ref, _, _ := d.now(); ref != release {
		t.Fatalf("after the seed the deputy environment is on %s, want %s", ref, release)
	}
	record(t, release)
	ref, dig, ver := d.now()
	if ref != "localhost/ao-tools-review" || dig == "" {
		t.Fatalf("not recorded: %s %q", ref, dig)
	}
	record(t, release)
	if _, _, v := d.now(); v != ver {
		t.Fatalf("a rerun made version %d after %d", v, ver)
	}
	for _, next := range []string{"localhost/ao-tools-review:3", "localhost/ao-tools-review:4"} {
		_, before, _ := d.now()
		record(t, next)
		if _, after, _ := d.now(); after == before {
			t.Fatalf("the release's %s was not followed", next)
		}
		d.save("ana", "", "", "2g")
	}
}

// An install the seed had put on the template's plain image is repaired; an image someone chose there stays.
func TestAPutOffImageIsRepairedAndAChosenOneStays(t *testing.T) {
	const release = "localhost/ao-tools-review:2"
	d := freshInstall(t)
	d.save("system", "image of the template", "docker.io/library/alpine", "")
	record(t, release)
	if ref, _, _ := d.now(); ref != "localhost/ao-tools-review" {
		t.Fatalf("the broken install was not repaired: %s", ref)
	}
	for _, c := range []struct{ actor, note string }{{"ana", ""}, {"system", "ao env-image"}, {"config-import", "config import"}} {
		d.save(c.actor, c.note, "docker.io/library/mine-"+c.actor, "")
		ref, dig, ver := d.now()
		record(t, release)
		record(t, "localhost/ao-tools-review:3")
		if r, g, v := d.now(); r != ref || g != dig || v != ver {
			t.Fatalf("the image saved by %s (%q) was replaced: %s %s version %d", c.actor, c.note, r, g, v)
		}
	}
	// an earlier release's record step wrote env-image's note with the release's own image: still the release's
	d.save("system", "ao env-image", "localhost/ao-tools-review", "")
	_, before, _ := d.now()
	record(t, "localhost/ao-tools-review:3")
	if _, after, _ := d.now(); after == before {
		t.Fatal("the release's image recorded by env-image was not followed")
	}
}

// An install from a saved config holds the release's repository with the old server's digest: nobody chose that, so the record step gives it the digest built here. The other image
// an import brings is the owner's (the test above).
func TestAnImportedReleaseImageFollowsTheRelease(t *testing.T) {
	const release = "localhost/ao-tools-review:2"
	d := freshInstall(t)
	for _, saved := range []string{"localhost/ao-tools-review", release, "localhost/ao-tools-review:1"} {
		d.save("config-import", "config import", saved, "")
		_, old, _ := d.now()
		record(t, release)
		if ref, dig, _ := d.now(); ref != "localhost/ao-tools-review" || dig == old {
			t.Fatalf("imported %s was left on %s %s", saved, ref, dig)
		}
	}
}
