package main

import (
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/envimage"
	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/pkg/store"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// admin env-image ENV IMAGE: records the digest of an image that is on this box as the environment's next version (design 6, "image by digest"). The image is built on the box
// (`ao box-images build`), so its digest is known only here: podman reports it as the first RepoDigest. A version is immutable, so a different image is a NEW version (everything else
// copied); the same digest again changes nothing. Runs in flight keep the version they started with.
func envImageCmd(ctx context.Context, env, image string) int {
	return pinEnvImage(ctx, env, image, false)
}

// pinEnvImage is env-image; release is the record step's move of the system environment, which leaves an image the owner chose and writes its own note.
func pinEnvImage(ctx context.Context, env, image string, release bool) int {
	info, err := envimage.Resolve(ctx, os.Getenv("PODMAN"), image)
	if err != nil {
		fmt.Fprintln(os.Stderr, "env-image:", err)
		return 1
	}
	ref, digest := info.Ref, info.Digest
	// An image without the labels leaves the environment's tools and browser flag as the last version had them.
	ch := store.EnvChange{Image: &ref, Digest: &digest, Tools: info.Tools, Note: "ao env-image"}
	if len(info.Tools) == 0 {
		ch.Tools = nil
	}
	if info.Browser {
		ch.Browser = &info.Browser
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "env-image:", err)
		return 1
	}
	defer db.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "env-image:", err)
		return 1
	}
	defer tx.Rollback(ctx)
	var envID int64
	var curDigest *string
	if err := tx.QueryRow(ctx, `SELECT e.id, ev.image_digest FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.name=$1 FOR UPDATE OF e`, env).Scan(&envID, &curDigest); err != nil {
		fmt.Fprintf(os.Stderr, "env-image: there is no environment %q with a saved version\n", env)
		return 1
	}
	if curDigest != nil && *curDigest == digest {
		fmt.Printf("env-image: %s already holds %s\n", env, digest)
		if c, err := imagebuild.CheckOf(ctx, db, digest); err == nil && c == nil {
			checkImage(ctx, imageChecker(db), "env-image", ref, digest) // pinned before images were checked
		}
		return 0
	}
	if release { // asked again under the lock: a save since the record step looked wins
		name, owned, err := store.SystemEnvImage(ctx, tx, image)
		if err != nil {
			fmt.Fprintln(os.Stderr, "env-image:", err)
			return 1
		}
		if name != env || !owned {
			return 0
		}
		ch.Note = store.ReleaseImageNote
	}
	var sys int64
	tx.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	ver, err := store.NewEnvVersion(ctx, tx, envID, sys, ch)
	if err != nil {
		fmt.Fprintln(os.Stderr, "env-image:", err)
		return 1
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'config','env.image',$2)`, sys, fmt.Sprintf("environment %s: image %s (version %d)", env, digest, ver)); err != nil {
		fmt.Fprintln(os.Stderr, "env-image:", err)
		return 1
	}
	if err := tx.Commit(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "env-image:", err)
		return 1
	}
	fmt.Printf("env-image: %s version %d holds %s\n", env, ver, digest)
	checkImage(ctx, imageChecker(db), "env-image", ref, digest)
	return 0
}

// imageChecker probes images as a run on them would start (pkg/imagebuild Checker): this box's podman and the browser seccomp profile every run on a project image gets.
func imageChecker(pool *pgxpool.Pool) *imagebuild.Checker {
	return &imagebuild.Checker{DB: pool, Podman: os.Getenv("PODMAN"), Seccomp: envOr("AO_SECCOMP_BROWSER", "/srv/ao_app/seccomp/browser.json")}
}

// checkImage reads from a newly pinned image what the harnesses need and says what it found. A check that cannot run leaves the image not checked (nothing is refused on it);
// it never undoes the pin.
func checkImage(ctx context.Context, c *imagebuild.Checker, who, ref, digest string) {
	got, err := c.Check(ctx, ref, digest)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "%s: %s was not checked for what the harnesses need: %v\n", who, ref, err)
	case len(got.Missing) > 0:
		fmt.Printf("%s: %s has no %s: a harness that needs them is refused on it before a run\n", who, ref, strings.Join(got.Missing, ", "))
	}
}

// pinImage is the Environment form's pin of an image on this box (pkg/service/environment Service.Pin): the same podman lookup and check as env-image.
func pinImage(pool *pgxpool.Pool) func(ctx context.Context, image string) (environment.Pin, error) {
	return func(ctx context.Context, image string) (environment.Pin, error) {
		info, err := envimage.Resolve(ctx, os.Getenv("PODMAN"), image)
		if err == nil {
			checkImage(ctx, imageChecker(pool), "pin", info.Ref, info.Digest)
		}
		return environment.Pin{Ref: info.Ref, Digest: info.Digest, Tools: info.Tools, Browser: info.Browser}, err
	}
}
