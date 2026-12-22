package main

import (
	"context"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
)

// configCmd: the configuration as files (the vps_config repository, LLD 2.3).
//
//	ao config export --out DIR   writes the current configuration into DIR (and removes the files of DIR it owns that are no longer in it); reads only: its connection is read-only
//	ao config import DIR         loads DIR into the database by the seed's rule (only adds; meant for a fresh install), then the skills skills.json names (skills.RestoreRef)
//
// AO_DSN is the database; with AO_SKILLS_DIR set the export also names the skills repository and its commit (skills.json): the setting skills_repo, else this box's directory
// (configexport.SkillsRepo); AO_SKILLS_COMMIT when given (ops/config-export-live.sh runs the export as a user that cannot read the repository, and its owner reads the commit), else the repository's main.
func configCmd(ctx context.Context, args []string) int {
	switch {
	case len(args) == 3 && args[0] == "export" && args[1] == "--out":
		return configExport(ctx, args[2])
	case len(args) == 2 && args[0] == "import":
		return configImport(ctx, args[1])
	}
	fmt.Fprintln(os.Stderr, "usage: ao config export --out DIR | ao config import DIR   (AO_DSN)")
	return 2
}

func configExport(ctx context.Context, dir string) int {
	cfg, err := pgxpool.ParseConfig(envOr("AO_DSN", store.DefaultDSN))
	if err != nil {
		fmt.Fprintln(os.Stderr, "config export:", err)
		return 1
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on" // the connection itself cannot write, under the READ ONLY transaction of Export
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config export:", err)
		return 1
	}
	defer db.Close()
	var head func(context.Context) (string, error)
	var local string
	if st := skillStore(); st != nil {
		head, local = st.Head, st.Repo
		if c := os.Getenv("AO_SKILLS_COMMIT"); c != "" {
			head = func(context.Context) (string, error) { return c, nil }
		}
	}
	files, err := configexport.Files(ctx, db, local, head)
	var removed int
	if err == nil {
		removed, err = configexport.Write(dir, files)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "config export:", err)
		return 1
	}
	fmt.Printf("config export: %d files in %s, %d stale removed\n", len(files), dir, removed)
	return 0
}

func configImport(ctx context.Context, dir string) int {
	files, err := configexport.Read(dir)
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("%s holds no config files", dir)
	}
	var db *pgxpool.Pool
	if err == nil {
		db, err = store.Open(ctx, os.Getenv("AO_DSN"))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "config import:", err)
		return 1
	}
	defer db.Close()
	out, err := seed.Import(ctx, db, files)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config import:", err)
		return 1
	}
	fmt.Println("config import:", out)
	if ref, ok := files["skills.json"]; ok {
		msg, err := skills.RestoreRef(ctx, skillStore(), ref)
		if err != nil {
			fmt.Fprintln(os.Stderr, "config import:", err)
			return 1
		}
		fmt.Println("config import:", msg)
	}
	return 0
}
