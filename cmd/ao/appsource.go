package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/store"
)

// workOf is the walled launcher's Work step: what a run finds in /work before it starts. A card's run gets its clone on the card's branch (gitsync Prepare). A run with no project and no card
// (a chat turn, a deputy check) gets a read-only look at the repository of the source project, the project the owner names on the Deputy-owner page (setting source_project), at the commit
// this build is, or at main when the build knows none (gitsync Snapshot). The source project keeps its own code host, token and webhook: nothing is made for the run. It is never taken
// back (workBack reads only a card's run), so nothing the agent writes there reaches the repository. source names that project's slug, "" when none is named.
func workOf(gs *gitsync.Store, source func(context.Context) (string, error), revision string) func(context.Context, contract.WakeSpec, string) error {
	if !gitsync.IsRevision(revision) {
		revision = ""
	}
	return func(ctx context.Context, sp contract.WakeSpec, work string) error {
		if sp.Project != "" || sp.CardKey != "" {
			return gs.Prepare(ctx, sp.Project, sp.CardKey, work)
		}
		slug, err := source(ctx)
		if err != nil || slug == "" {
			return err
		}
		return gs.Snapshot(ctx, slug, revision, work)
	}
}

// sourceProject reads the setting source_project (the owner's choice on the Deputy-owner page); "" when none is named.
func sourceProject(pool *pgxpool.Pool) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return config.Get(ctx, store.SettingsUnit{DB: pool}.Read().Settings(), config.SourceProject)
	}
}
