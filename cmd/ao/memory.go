package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store"

	"github.com/jackc/pgx/v5/pgxpool"
)

// memoryCmd: `ao memory seed` makes the shared, agent and project namespaces complete and imports the curated notes of seed/ into them as active notes by the owner (backlog M4.1). It asks
// the broker for everything that needs a token (it holds none), writes the memory servers' rows and the token names itself, and prints the count each namespace holds AFTER the import, read back with list_memory, not
// the number sent. Each namespace is one hms project of the same name.
//
//	seed/shared/memory/*.md            -> ao-shared      (kept current: how the app works)
//	seed/shared/defaults/*.md          -> ao-shared      (optional defaults, added once per install, then the owner's)
//	seed/agents/<agent>/memory/*.md    -> ao-a-<agent>
//	seed/projects/<slug>/memory/*.md   -> ao-p-<slug>      (only for a project that exists in the database; --projects-dir DIR also reads DIR/<slug>/memory, fixtures for tests and CI)
//
// Safe to run again: the namespaces are completed, a note already stored is left as it is (learn is idempotent on the text), a seed note whose line left the files is retired
// (memory.Seed), and no project outside this product's `ao-` names is touched. A seed directory without shared/memory is refused: read as "no lines", it would retire every seed note.
func memoryCmd(ctx context.Context, args []string) int {
	if len(args) < 1 || args[0] != "seed" {
		fmt.Fprintln(os.Stderr, "usage: ao memory seed [--seed-dir seed] [--projects-dir DIR]   (AO_DSN, AO_ADMIN_SOCK, AO_MEMORY_URL)")
		return 2
	}
	fs := flag.NewFlagSet("memory seed", flag.ContinueOnError)
	dir, projDir := seedDirFlags(fs)
	if fs.Parse(args[1:]) != nil {
		return 2
	}
	if fi, err := os.Stat(filepath.Join(*dir, "shared", "memory")); err != nil || !fi.IsDir() {
		fmt.Fprintf(os.Stderr, "memory seed: %s is not a seed directory (no shared/memory in it)\n", *dir)
		return 2
	}
	url := os.Getenv("AO_MEMORY_URL")
	if url == "" {
		fmt.Fprintln(os.Stderr, "memory seed: AO_MEMORY_URL (the memory service's address) is not set")
		return 1
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "memory seed:", err)
		return 1
	}
	defer db.Close()
	adm := broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	p := &provision.P{DB: db, Admin: adm, Mount: envOr("AO_BAO_MOUNT", "agent_orchestrator")}
	if err := p.Servers(ctx, strings.TrimRight(url, "/")+"/mcp"); err != nil {
		fmt.Fprintln(os.Stderr, "memory seed:", err)
		return 1
	}
	rc := 0
	do := func(scope, ns, project, notesDir string) {
		var err error
		if scope == "project" { // a project is made complete by the same call the dialog makes: memory, the vault folder, the journal; a project that is not complete says so
			if failed := p.Project(ctx, project); len(failed) > 0 {
				err = fmt.Errorf("creation is incomplete: %s", strings.Join(failed, "; "))
			}
		} else {
			err = p.Namespace(ctx, scope, ns, project)
			if err == nil && scope == "shared" { // before the seed, so the count printed below holds the defaults on the first run as on every later one
				err = sowShared(ctx, db, adm, *dir)
			}
		}
		if err != nil {
			fmt.Printf("FAIL %s: %v\n", ns, err)
			rc = 1
			return
		}
		notes, ok, err := seedNotes(scope, notesDir)
		if err == nil && !ok {
			fmt.Printf("namespace %-24s project %-14s not in the seed: its notes are left as they are\n", ns, project)
			return
		}
		if err != nil {
			fmt.Printf("FAIL %s: %v\n", ns, err)
			rc = 1
			return
		}
		held, err := importVia(ctx, adm, ns, notes)
		if err != nil {
			fmt.Printf("FAIL %s: %v\n", ns, err)
			rc = 1
			return
		}
		fmt.Printf("namespace %-24s project %-14s sent %3d notes, holds %3d active\n", ns, project, len(notes), held)
	}
	do("shared", memory.Shared, "factory", filepath.Join(*dir, "shared", "memory"))
	agents, projects, err := namesOf(ctx, db)
	if err != nil {
		fmt.Fprintln(os.Stderr, "memory seed:", err)
		return 1
	}
	for _, a := range agents {
		ns, err := memory.AgentNS(a)
		if err != nil {
			fmt.Printf("FAIL agent %s: %v\n", a, err)
			rc = 1
			continue
		}
		do("agent", ns, a, filepath.Join(*dir, "agents", a, "memory"))
	}
	for _, pr := range projects {
		ns, err := memory.ProjectNS(pr)
		if err != nil {
			fmt.Printf("FAIL project %s: %v\n", pr, err)
			rc = 1
			continue
		}
		do("project", ns, pr, projectNotesDir(*dir, *projDir, pr))
	}
	return rc
}

// seedNotes reads a namespace's notes from its folder in the seed directory. ok is false for an agent or project with no folder there: it is not the seed's (the owner's project,
// made in the GUI or restored from the export), so nothing is sent and nothing retired. Seeding it with no notes would retire every seed note it has (memory.Seed).
func seedNotes(scope, dir string) (notes []string, ok bool, err error) {
	if fi, serr := os.Stat(dir); scope != "shared" && (serr != nil || !fi.IsDir()) {
		return nil, false, nil
	}
	notes, err = memory.ReadNotes(dir)
	return notes, true, err
}

// sowShared adds the default notes to the shared namespace (sowDefaults) and says what it did.
func sowShared(ctx context.Context, db *pgxpool.Pool, adm broker.AdminClient, seedDir string) error {
	msg, err := sowDefaults(ctx, db, func(tool string, args map[string]any) (string, error) {
		return adm.MemoryCall(ctx, memory.Shared, memory.Admin, tool, args)
	}, seedDir)
	if err != nil {
		return fmt.Errorf("the default notes: %w", err)
	}
	fmt.Println("shared memory:", msg)
	return nil
}

// namesOf lists the agents and the projects that get a memory namespace: an archived project (or one being deleted) gets no memory or vault folder again.
func namesOf(ctx context.Context, db *pgxpool.Pool) (agents, projects []string, err error) {
	for _, q := range []struct {
		sql string
		out *[]string
	}{{`SELECT name FROM ao.agents WHERE archived_at IS NULL ORDER BY name`, &agents}, {`SELECT slug FROM ao.projects WHERE archived_at IS NULL ORDER BY slug`, &projects}} {
		rows, qerr := db.Query(ctx, q.sql)
		if qerr != nil {
			return nil, nil, qerr
		}
		for rows.Next() {
			var n string
			rows.Scan(&n)
			*q.out = append(*q.out, n)
		}
		rows.Close()
	}
	return
}

func importVia(ctx context.Context, adm broker.AdminClient, ns string, notes []string) (int, error) {
	return memory.Seed(func(tool string, args map[string]any) (string, error) {
		return adm.MemoryCall(ctx, ns, memory.Admin, tool, args)
	}, ns, notes)
}

// provisionCmd: `ao provision <slug> <prefix> <workflow> <kind>` is the New project dialog without the page: the same pkg/provision Create (Ensure: for a slug that exists it is the retry), for a box script and for a project that the seed has no
// project.json for. Safe to run again on an existing project: it finishes whatever step is missing.
func provisionCmd(ctx context.Context, args []string) int {
	if len(args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: ao provision <slug> <prefix> <workflow> <kind>   (AO_DSN, AO_ADMIN_SOCK)")
		return 2
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "provision:", err)
		return 1
	}
	defer db.Close()
	var sys int64
	db.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' LIMIT 1`).Scan(&sys)
	p := &provision.P{DB: db, Admin: broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}, Mount: envOr("AO_BAO_MOUNT", "agent_orchestrator")}
	failed, err := p.Ensure(ctx, provision.New{Slug: args[0], Prefix: args[1], Workflow: args[2], Kind: args[3]}, sys)
	if err != nil {
		fmt.Fprintln(os.Stderr, "provision:", err)
		return 1
	}
	if len(failed) > 0 {
		fmt.Println("provision: incomplete:", failed)
		return 1
	}
	fmt.Println("provision: project", args[0], "is complete")
	return 0
}

// seedDirFlags registers --seed-dir and --projects-dir (an extra directory of fixture projects, <dir>/<slug>/memory/*.md; tests and CI only, deploys never pass it).
func seedDirFlags(fs *flag.FlagSet) (dir, projDir *string) {
	return fs.String("seed-dir", "seed", "the seed directory"), fs.String("projects-dir", "", "an extra directory of fixture projects (tests and CI only: ci/fixtures/projects)")
}

// projectNotesDir is where a project's seed notes are: the fixtures' directory when it holds the project's memory, else the seed's own.
func projectNotesDir(seedDir, projDir, slug string) string {
	if fi, err := os.Stat(filepath.Join(projDir, slug, "memory")); projDir != "" && err == nil && fi.IsDir() {
		return filepath.Join(projDir, slug, "memory")
	}
	return filepath.Join(seedDir, "projects", slug, "memory")
}
