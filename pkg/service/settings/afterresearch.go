package settings

import (
	"context"
	"fmt"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/settings"
)

// AfterResearch says whether the owner allows a held class (or the credentialed tool servers, "toolservers") in a research-marked turn without Do it (setting
// deputy_after_research_<name>). Read at every call, no cache. A free class or a name that is none is an error; a missing row is off.
func (s *Service) AfterResearch(ctx context.Context, name string) (bool, error) {
	k, ok := config.AfterResearchKey(name)
	if !ok {
		return false, fmt.Errorf("%q has no switch after research (it is free, or no such class)", name)
	}
	return config.Get(ctx, s.UoW.Read().Settings(), k)
}

// AfterResearchAll is every held one's switch, for the Deputy-owner page.
func (s *Service) AfterResearchAll(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	for _, a := range config.AfterResearchSwitches {
		on, err := config.Get(ctx, s.UoW.Read().Settings(), a.Key)
		if err != nil {
			return nil, err
		}
		out[a.Name] = on
	}
	return out, nil
}

// SetAfterResearch turns one "allowed after research without confirmation" switch on or off, with its history row. Only the owner's page calls it: the deputy-owner's gateway has no
// action that reaches it.
func (s *Service) SetAfterResearch(ctx context.Context, by contract.ActorID, name string, on bool) error {
	if err := needActor(by); err != nil {
		return err
	}
	k, ok := config.AfterResearchKey(name)
	if !ok {
		return contract.Refuse(400, "no such switch after research")
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		what := map[bool]string{true: "allowed %s after research without confirmation", false: "%s after research waits for Do it again"}[on]
		return put(ctx, r, by, k.Name, on, "settings.deputy_after_research", fmt.Sprintf(what, name))
	})
}
