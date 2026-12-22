package settings

import (
	"context"
	"slices"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/settings"
)

// SourcePage is what the Deputy-owner page shows of the source project.
type SourcePage struct {
	Current string   // the project named, "" for none
	Options []string // the projects that hold a repository, which may be named
}

// SourceProject reads the setting source_project and the projects it may name.
func (s *Service) SourceProject(ctx context.Context) (SourcePage, error) {
	cur, err := config.Get(ctx, s.UoW.Read().Settings(), config.SourceProject)
	if err != nil {
		return SourcePage{}, err
	}
	opts, err := s.UoW.Read().Projects().WithRepo(ctx)
	return SourcePage{Current: cur, Options: opts}, err
}

// SetSourceProject names the project whose repository a run with no card (a chat turn, a deputy check) finds in /work, read-only at the commit this app runs. The project keeps its own
// code host, repository and token: nothing is made or copied for the run. Only a project that holds a repository may be named; "" takes the setting back (such a run has an empty /work).
func (s *Service) SetSourceProject(ctx context.Context, by contract.ActorID, slug string) error {
	if err := needActor(by); err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		if slug == "" {
			if err := r.Settings().Delete(ctx, config.SourceProject.Name); err != nil {
				return err
			}
			return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "settings.source_project", Summary: "cleared the source project: a run with no card has an empty /work"})
		}
		opts, err := r.Projects().WithRepo(ctx)
		if err != nil {
			return err
		}
		if !slices.Contains(opts, slug) {
			return contract.Refuse(422, "Not saved: %s is not a project with a repository (a code host is picked on its Settings).", slug)
		}
		return put(ctx, r, by, config.SourceProject.Name, slug, "settings.source_project", "set the source project to "+slug+": a run with no card reads its repository in /work")
	})
}
