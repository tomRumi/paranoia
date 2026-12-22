package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/screens/health"
)

// boxImagesCmd is `ao box-images list|status|build [--all] [--record]`, as the user whose podman runs the agents (the app's user: images are per user). list prints the refs
// of images/tools/images.txt; status prints each image's state and exits 1, with a "not ready: ..." line, when one is missing or stale; build builds what is missing or stale
// (everything with --all) and, with --record (needs AO_DSN), records the digest of each box image as the next version of every environment that names it (`ao admin
// env-image`: the same digest again changes nothing), so the system's environments run on what was built. A deploy runs build --record; so does the Health page's Build button
// (boximages.Job).
func boxImagesCmd(ctx context.Context, args []string) int {
	b := &boximages.Box{Podman: os.Getenv("PODMAN")}
	switch {
	case len(args) == 1 && args[0] == "list":
		all, err := boximages.List()
		if err != nil {
			fmt.Fprintln(os.Stderr, "box-images:", err)
			return 1
		}
		for _, im := range all {
			fmt.Println(im.Ref)
		}
		return 0
	case len(args) == 1 && args[0] == "status":
		sts, err := b.State(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "box-images:", err)
			return 1
		}
		for _, s := range sts {
			fmt.Printf("%s %s\n", s.Ref, s.State)
		}
		if nr := boximages.NotReady(sts); nr != "" {
			fmt.Printf("not ready: box images %s. No card of a project with code can run until they are built: Health, Box images, Build.\n", nr)
			return 1
		}
		return 0
	case len(args) >= 1 && args[0] == "build":
		all, record, ok := buildFlags(args[1:])
		if !ok {
			break
		}
		if err := b.Build(ctx, os.Stdout, all); err != nil {
			fmt.Fprintln(os.Stderr, "box-images: not built:", err)
			return 1
		}
		if record {
			return recordBoxImages(ctx)
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: ao box-images list|status|build [--all] [--record]")
	return 2
}

func buildFlags(args []string) (all, record, ok bool) {
	for _, a := range args {
		switch a {
		case "--all":
			all = true
		case "--record":
			record = true
		default:
			return false, false, false
		}
	}
	return all, record, true
}

// recordBoxImages gives every environment whose current version names a box image that image's digest on this box, as env-image does.
func recordBoxImages(ctx context.Context) int {
	all, err := boximages.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "box-images:", err)
		return 1
	}
	var refs []string
	for _, im := range all {
		refs = append(refs, im.Ref)
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "box-images: record:", err)
		return 1
	}
	envs, err := store.EnvsOnImages(ctx, db, refs)
	db.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "box-images: record:", err)
		return 1
	}
	rc := 0
	for _, e := range envs {
		rc = max(rc, envImageCmd(ctx, e.Name, e.Image))
	}
	return rc
}

// boxImages is what the Health page reads and starts: the box's images (Box) and the build its button starts (Job), which records who pressed it.
type boxImages struct {
	box  *boximages.Box
	job  *boximages.Job
	pool *pgxpool.Pool
}

func newBoxImages(pool *pgxpool.Pool, instance string) *boxImages {
	return &boxImages{box: &boximages.Box{Podman: os.Getenv("PODMAN")}, pool: pool,
		job: &boximages.Job{Dir: filepath.Join(envOr("AO_BUILD_DIR", "/srv/ao_app/builds"), "box-images"), Instance: instance}}
}

func (x *boxImages) State(ctx context.Context) ([]boximages.Status, boximages.JobState, error) {
	sts, err := x.box.State(ctx)
	return sts, x.job.Read(ctx), err
}

func (x *boxImages) Start(ctx context.Context, by int64) error {
	if err := x.job.Start(ctx); err != nil {
		return err
	}
	return store.UnitOfWork{DB: x.pool}.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "box.images.build", Link: boximages.Fix,
			Summary: "started a build of the box images that are missing or stale"})
	})
}

var _ health.BoxImages = (*boxImages)(nil)
