package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/envimage"
	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

// imageRunner is the builder of project images, behind the launcher's own walls (OpenBuildNetwork). It needs the holder image of a build's network (AO_HOLDER_IMAGE, the pinned
// step image) and the builder image (AO_BUILDER_IMAGE, podman in a container), both pinned in ops/pins.txt and pulled by ops/deploy.sh; without them the instance does not build
// and the project's image page says so.
func imageRunner(pool *pgxpool.Pool, w *launcher.Walls) *imagebuild.Runner {
	holder, builder := os.Getenv("AO_HOLDER_IMAGE"), os.Getenv("AO_BUILDER_IMAGE")
	if holder == "" || builder == "" {
		return nil
	}
	return &imagebuild.Runner{DB: pool, Net: w, Podman: os.Getenv("PODMAN"), Instance: w.Instance, Dir: envOr("AO_BUILD_DIR", "/srv/ao_app/builds"), Holder: holder, Builder: builder,
		Seccomp: w.Seccomp, Never: func(c context.Context) ([]string, error) { return neverHosts(c, pool) },
		Resolve: func(ctx context.Context, image string) (envimage.Info, error) {
			return envimage.Resolve(ctx, os.Getenv("PODMAN"), image)
		}}
}

// runImageBuilds finishes ended builds every 3 s (pin or fail; a pin also prunes, Runner.Prune).
func runImageBuilds(ctx context.Context, r *imagebuild.Runner) {
	os.MkdirAll(r.Dir, 0o700)
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		r.Reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// imageJobCmd is `ao imagebuild-job <build dir>`: one build, inside its unit (imagebuild.RunJob).
func imageJobCmd(ctx context.Context, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: ao imagebuild-job <build dir>")
		return 2
	}
	if err := imagebuild.RunJob(ctx, args[0], nil); err != nil { // podman is the plan's (PODMAN, as the app runs it)
		fmt.Fprintln(os.Stderr, "imagebuild-job:", err)
		return 1
	}
	return 0
}

// rebuildMissing is `ao image rebuild-missing [--list]`, run by ops/restore.sh: a restored server has none of the images that were built on the old one. --list only names them; without
// it each one with a recipe is built, one at a time, and the app's loop ends each build.
func rebuildMissing(ctx context.Context, r *imagebuild.Runner, present func(context.Context, string) (bool, error), by int64, list bool) int {
	say := func(s string) { fmt.Println("image: " + s) }
	if list {
		lost, err := r.Missing(ctx, present)
		if err != nil {
			fmt.Fprintln(os.Stderr, "image:", err)
			return 1
		}
		for _, l := range lost {
			if l.Build {
				fmt.Println("build " + l.Name)
			} else {
				fmt.Println("norecipe " + l.Name + ": " + l.Why)
			}
		}
		return 0
	}
	tick := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return nil
		}
	}
	if err := r.Rebuild(ctx, by, present, tick, say); err != nil {
		fmt.Fprintln(os.Stderr, "image:", err)
		return 1
	}
	return 0
}

// imageCmd is `ao image rebuild-missing [--list]` (rebuildMissing) and `ao image template-build [--again]`: the template environment's image built on the default stack (imagebuild.StartStack), queued and not waited for: the app's
// loop finishes it and the Health page shows it. The install queues it after the deploy (ops/deploy.sh), so the install's time does not grow. Without --again it first checks
// the template's image (Checker, read from the image itself) and queues only while that image lacks what an installed harness needs (a fresh install's alpine) and no stack
// build of it is running or ok, so an upgrade never rebuilds by itself, a template that has what the harnesses need is left as it is, and one that cannot be checked too.
func imageCmd(ctx context.Context, args []string) int {
	rebuild := len(args) >= 1 && args[0] == "rebuild-missing" && (len(args) == 1 || len(args) == 2 && args[1] == "--list")
	if !rebuild && (len(args) < 1 || args[0] != "template-build" || len(args) > 2 || (len(args) == 2 && args[1] != "--again")) {
		fmt.Fprintln(os.Stderr, "usage: ao image template-build [--again] | ao image rebuild-missing [--list]")
		return 2
	}
	pool, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "image:", err)
		return 1
	}
	defer pool.Close()
	walls := newWalls(pool, envOr("AO_RUNDIR", "/srv/ao_app/runs"), envOr("AO_INSTANCE", "ao"))
	r := imageRunner(pool, walls)
	if r == nil {
		fmt.Println("image: this instance does not build images (AO_HOLDER_IMAGE and AO_BUILDER_IMAGE are not set); the template keeps its image")
		return 0
	}
	var sys int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys); err != nil {
		fmt.Fprintln(os.Stderr, "image: no system actor:", err)
		return 1
	}
	if rebuild {
		return rebuildMissing(ctx, r, walls.ImagePresent, sys, len(args) == 2)
	}
	if len(args) == 1 {
		if ref, digest, err := imagebuild.EnvImage(ctx, pool, 0); err == nil && digest != "" {
			checkImage(ctx, imageChecker(pool), "image", ref, digest) // the template's image, read from itself: a fresh install's alpine lacks what the harnesses need
		}
		if why, err := imagebuild.TemplateBuilt(ctx, pool, imagebuild.DefaultStack); err != nil || why != "" {
			if err != nil {
				fmt.Fprintln(os.Stderr, "image:", err)
				return 1
			}
			fmt.Println("image: not queued:", why)
			return 0
		}
	}
	id, err := r.StartStack(ctx, imagebuild.DefaultStack, sys)
	if err != nil {
		fmt.Fprintln(os.Stderr, "image:", err)
		return 1
	}
	fmt.Printf("image: build %d of the %s stack queued for the template environment; Health shows it\n", id, imagebuild.DefaultStack)
	return 0
}
