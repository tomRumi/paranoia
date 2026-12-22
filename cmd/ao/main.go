// Command ao (Agent Orchestrator) is the app's binary: serve, migrate, admin. Only this package (and cmd/ao-broker, the broker's own binary) wires packages together.
package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/store"
)

// revision is the commit this binary was built from, set by ci/checks.sh with -ldflags.
var revision = "unknown"

// version (2.0.3, ops/version.sh) and released (the build's day) are a release's, set by ops/build.sh with -ldflags; empty in a build of no release.
var version, released string

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: ao <serve|janitor|box-images|migrate|seed|harness|admin|memory|mcp|skills|git|provision|project|sitehealth|connhealth|config|codehost|version>")
		os.Exit(2)
	}
	ctx := context.Background()
	switch os.Args[1] {
	case "version":
		_, top, _ := store.Known(migrations.FS)
		fmt.Printf("ao schema-version=%d revision=%s\n", top, revision)
	case "migrate":
		dsn := os.Getenv("AO_DSN")
		var files fs.FS = migrations.FS
		if len(os.Args) == 4 && os.Args[2] == "--dir" { // an operator's own directory of numbered files
			files = os.DirFS(os.Args[3])
		}
		applied, err := store.Migrate(ctx, dsn, files)
		if err != nil {
			fmt.Fprintln(os.Stderr, "migrate:", err)
			os.Exit(1)
		}
		fmt.Printf("migrate: applied %v\n", applied)
	case "serve":
		os.Exit(serveCmd(ctx))
	case "janitor":
		os.Exit(janitorCmd(ctx, os.Args[2:]))
	case "image":
		os.Exit(imageCmd(ctx, os.Args[2:]))
	case "box-images":
		os.Exit(boxImagesCmd(ctx, os.Args[2:]))
	case "imagebuild-job": // the inside of a project image build's unit (pkg/imagebuild RunJob); started by the app, not by hand
		os.Exit(imageJobCmd(ctx, os.Args[2:]))
	case "seed":
		os.Exit(seedCmd(ctx, os.Args[2:]))
	case "harness":
		os.Exit(harnessCmd(ctx, os.Args[2:]))
	case "admin":
		os.Exit(adminCmd(ctx, os.Args[2:]))
	case "project":
		os.Exit(projectCmd(ctx, os.Args[2:]))
	case "provision":
		os.Exit(provisionCmd(ctx, os.Args[2:]))
	case "skills":
		os.Exit(skillsCmd(ctx, os.Args[2:]))
	case "git":
		os.Exit(gitCmd(ctx, os.Args[2:]))
	case "sitehealth":
		os.Exit(sitehealthCmd(ctx, os.Args[2:]))
	case "connhealth":
		os.Exit(connhealthCmd(ctx, os.Args[2:]))
	case "memory":
		os.Exit(memoryCmd(ctx, os.Args[2:]))
	case "mcp":
		os.Exit(mcpCmd(ctx, os.Args[2:]))
	case "config":
		os.Exit(configCmd(ctx, os.Args[2:]))
	case "codehost":
		os.Exit(codehostCmd(ctx, os.Args[2:]))
	default:
		fmt.Fprintln(os.Stderr, "unknown command", os.Args[1])
		os.Exit(2)
	}
}
