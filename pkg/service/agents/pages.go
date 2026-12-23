package agents

import (
	"context"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
)

// Choices are what the Config form offers: the enabled providers, the models of the provider picked and the proven harnesses, one of them picked.
type Choices struct {
	Providers []agents.Provider
	Models    []string
	Harnesses []agents.HarnessOpt
}

// Choose is the form's choices for the provider named: keep is the harness the form has now, follow (the owner just picked a provider) lets the harness follow the provider (agents.PickHarness).
func (s *Service) Choose(ctx context.Context, provider, keep string, follow bool) (Choices, error) {
	r := s.UoW.Read().Agents()
	var c Choices
	var err error
	if c.Providers, err = r.EnabledProviders(ctx); err != nil {
		return c, err
	}
	if c.Models, err = r.EnabledModels(ctx, provider); err != nil {
		return c, err
	}
	hs, err := r.ProvenHarnesses(ctx, provider)
	c.Harnesses = agents.PickHarness(hs, keep, follow)
	return c, err
}

// ChatEnv names the environment chat sessions run in; empty when it cannot be told, and the page then leaves the line out.
func (s *Service) ChatEnv(ctx context.Context) string {
	name, _ := s.UoW.Read().Agents().ChatEnv(ctx)
	return name
}

// TokenInContainer says whether a run of the provider holds the real sign-in in its container (integrations.TokenInContainer); false for a provider that is gone.
func (s *Service) TokenInContainer(ctx context.Context, providerID int64) (bool, error) {
	p, ok, err := s.UoW.Read().Agents().ProviderByID(ctx, providerID)
	return ok && integrations.TokenInContainer(integrations.AuthKind(p.Auth)), err
}

// Models is the models a provider gives an agent: the one list the form offers and a save accepts.
func (s *Service) Models(ctx context.Context, provider string) ([]string, error) {
	return s.UoW.Read().Agents().EnabledModels(ctx, provider)
}

// Instructions is the current text of the common rules or of a project's instructions, its version and the newest versions.
type Instructions struct {
	Text     string
	Version  int
	Versions []agents.VersionRow
}

// Common is the common rules: read by every agent in every run, before its own instructions.
func (s *Service) Common(ctx context.Context) (Instructions, error) {
	return s.instructions(ctx, nil)
}

// Project is the instructions of the project with that slug; a missing or archived project is a 404 refusal.
func (s *Service) Project(ctx context.Context, slug string) (Instructions, error) {
	id, err := s.UoW.Read().Instructions().Project(ctx, slug)
	if err != nil {
		return Instructions{}, err
	}
	return s.instructions(ctx, &id)
}

func (s *Service) instructions(ctx context.Context, project *int64) (out Instructions, err error) {
	r := s.UoW.Read().Instructions()
	if out.Text, out.Version, err = r.Latest(ctx, project); err != nil {
		return out, err
	}
	out.Versions, err = r.Versions(ctx, project, versionsShown)
	return out, err
}

// SaveCommon saves the common rules as the next version.
func (s *Service) SaveCommon(ctx context.Context, by contract.ActorID, text string) (int, error) {
	return s.saveInstructions(ctx, by, SetupNote, text, func(agents.Repos) (*int64, string, error) { return nil, "common rules", nil })
}

// SaveProject saves the instructions of the project with that slug as the next version; an empty, missing or archived project is a 404 refusal, before anything is written.
func (s *Service) SaveProject(ctx context.Context, by contract.ActorID, slug, text string) (int, error) {
	return s.saveInstructions(ctx, by, SetupNote, text, func(r agents.Repos) (*int64, string, error) {
		id, err := r.Instructions().Project(ctx, slug)
		if err != nil {
			return nil, "", err
		}
		return &id, "project instructions of " + slug, nil
	})
}

// saveInstructions is the one way the common rules and a project's instructions change: scope names the target (nil project = common rules), the project must exist, the text must not be empty or equal to the current one, the next version
// number is taken under the advisory lock, the version carries note, and the save leaves a history row.
func (s *Service) saveInstructions(ctx context.Context, by contract.ActorID, note, text string, scope func(agents.Repos) (*int64, string, error)) (int, error) {
	if by <= 0 {
		return 0, contract.Refuse(400, "a change needs the actor who made it")
	}
	var next int
	err := s.UoW.Do(ctx, func(ctx context.Context, r agents.Repos) error {
		project, what, err := scope(r)
		if err != nil {
			return err
		}
		text = agents.CleanText(text)
		if text == "" {
			return contract.Refuse(422, "These instructions cannot be empty: a run with nothing to follow is not started.")
		}
		if err := r.Instructions().Lock(ctx); err != nil {
			return err
		}
		old, ver, err := r.Instructions().Latest(ctx, project)
		if err != nil {
			return err
		}
		if old != "" && strings.TrimSpace(old) == text {
			return contract.Refuse(422, "Nothing changed: this is version %d.", ver)
		}
		next = ver + 1
		if err := r.Instructions().Add(ctx, project, next, text, note, int64(by)); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "instructions.saved", ProjectID: project, Summary: fmt.Sprintf("%s saved (version %d)", what, next)})
	})
	return next, err
}
