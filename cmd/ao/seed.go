package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
)

// seed: loads seed/ (providers, harness, env, agents, settings, workflows, projects) into the database. Safe to run again.
// --contract-ok records that the harness passed ci/harness-contract on this box (the run script passes it only after the test went green).
// --install runs only the install phase (R29 a): the servers that belong to this box (seed.Install; with AO_MEMORY_URL also the memory servers), before `ao config import`
// lays the owner's config on it. The full seed runs that phase first too. The addresses come from this install's env: AO_DEPUTY_TOOLS_LISTEN, AO_MEMORY_URL, AO_BAO_MOUNT.
func seedCmd(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	dir := fs.String("seed-dir", "seed", "the seed directory")
	harness := fs.String("harness-dir", "", "the fake harness tree on this box (hashed into harness_versions)")
	never := fs.String("never-hosts-file", "", "a file outside the repository with the real site's hosts, one per line: they are added to the never list (ops/deploy.sh passes /etc/ao_app/never-hosts)")
	projDir := fs.String("projects-dir", "", "an extra directory of fixture projects (tests and CI only: ci/fixtures/projects; deploys never pass it)")
	ok := fs.Bool("contract-ok", false, "the harness passed the contract test")
	install := fs.Bool("install", false, "only the install phase: this box's own servers, before `ao config import`")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		return 1
	}
	defer db.Close()
	var out string
	if *install {
		out, err = seed.Install(ctx, db, *dir)
	} else {
		out, err = seed.Apply(ctx, db, *dir, seed.Options{HarnessDir: *harness, ContractOK: *ok, NeverHostsFile: *never, ProjectsDir: *projDir})
	}
	if url := os.Getenv("AO_MEMORY_URL"); err == nil && url != "" { // the memory servers at this box's hms (`ao memory seed` writes them too, with the namespaces)
		err = (&provision.P{DB: db, Mount: envOr("AO_BAO_MOUNT", "agent_orchestrator")}).Servers(ctx, strings.TrimRight(url, "/")+"/mcp")
		out += "; memory servers at " + url
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		return 1
	}
	fmt.Println("seed:", out)
	return 0
}
