package main

import (
	"context"
	"fmt"
	"os"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store"
)

// projectCmd is `ao project delete <slug> --confirm <slug>`: the project page's Delete, called on the box by whoever may run the app's binary with its database and broker socket
// (the owner, or a session the owner sent). It calls provision.Delete, the one implementation, with the system actor: the history row says the delete came from here.
func projectCmd(ctx context.Context, args []string) int {
	if len(args) != 4 || args[0] != "delete" || args[2] != "--confirm" {
		fmt.Fprintln(os.Stderr, "usage: ao project delete <slug> --confirm <slug>   (AO_DSN, AO_ADMIN_SOCK, AO_GIT_DIR)")
		return 2
	}
	slug, confirm := args[1], args[3]
	git := gitStore()
	if git == nil { // a guessed folder could be another install's
		fmt.Fprintln(os.Stderr, "project: AO_GIT_DIR is not set, so the project's git copy on this server cannot be removed. Set it as the app's app.env does. Nothing was deleted.")
		return 1
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "project:", err)
		return 1
	}
	defer db.Close()
	var sys int64
	if err := db.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' LIMIT 1`).Scan(&sys); err != nil {
		fmt.Fprintln(os.Stderr, "project: no system actor:", err)
		return 1
	}
	adm := broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	gone, err := provision.Delete(ctx, db, adm, git, slug, confirm, sys)
	if err != nil {
		fmt.Fprintln(os.Stderr, "project:", err)
		return 1
	}
	fmt.Printf("project: %s deleted. repository: %s; memory: %s; vault: %s; git copy on this server: %s\n", slug, orNone(gone.Repo), orNone(gone.Memory), orNone(gone.Vault), gone.Git)
	return 0
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
