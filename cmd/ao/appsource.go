package main

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/store"
)

// workOf is the walled launcher's Work step: what a run finds in /work before it starts. A card's run gets its clone on the card's branch (gitsync Prepare). A run with no project and no card
// (a chat turn, a deputy check) gets a read-only look at the repository of the source project, the project the owner names on the Deputy-owner page (setting source_project), at the commit
// this build is, or at main when the build knows none (gitsync Snapshot). The source project keeps its own code host, token and webhook: nothing is made for the run. It is never taken
// back (workBack reads only a card's run), so nothing the agent writes there reaches the repository. source names that project's slug, "" when none is named. A source project that cannot show that
// commit does not stop the run: the step's notice says it works without source and why.
func workOf(gs *gitsync.Store, source func(context.Context) (string, error), revision string) func(context.Context, contract.WakeSpec, string) (head, notice string, err error) {
	if !gitsync.IsRevision(revision) {
		revision = ""
	}
	return func(ctx context.Context, sp contract.WakeSpec, work string) (head, notice string, err error) {
		if sp.Project != "" || sp.CardKey != "" {
			head, err := gs.Prepare(ctx, sp.Project, sp.CardKey, work, sp.Mode == "ro")
			return head, "", err
		}
		slug, err := source(ctx)
		if err != nil || slug == "" {
			return "", "", err
		}
		err = gs.Snapshot(ctx, slug, revision, work)
		var ns *gitsync.NoSourceError
		if errors.As(err, &ns) {
			return "", chat.SourceLine + " " + ns.Error() + ".", nil
		}
		if _, ok := gs.Repo(slug); err == nil && !ok {
			return "", chat.SourceLine + " the project " + slug + " named as the source keeps no repository.", nil
		}
		return "", "", err
	}
}

// sourceProject reads the setting source_project (the owner's choice on the Deputy-owner page); "" when none is named.
func sourceProject(pool *pgxpool.Pool) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return config.Get(ctx, store.SettingsUnit{DB: pool}.Read().Settings(), config.SourceProject)
	}
}
