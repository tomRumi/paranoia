package settings

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/settings"
)

// ScreenBackends are the scorers the screen setting may name. "none" screens nothing: the owner chose no screening, so a research answer is shown and given with no mark.
var ScreenBackends = []string{"clef", "none"}

// ScreenPage is what the Deputy-owner page shows of the screen: the three settings and the providers whose key the broker may use for the scorer's calls.
type ScreenPage struct {
	Backend   string
	Threshold float64
	Provider  string   // "" none is chosen yet
	Providers []string // the live providers with a bearer key in the vault (an OpenRouter provider is one)
}

// Screen reads the screen settings (screen_backend, screen_threshold, screen_provider) and the providers that may be named.
func (s *Service) Screen(ctx context.Context) (ScreenPage, error) {
	rd := s.UoW.Read()
	var p ScreenPage
	var err error
	if p.Backend, err = config.Get(ctx, rd.Settings(), config.ScreenBackend); err != nil {
		return p, err
	}
	if p.Threshold, err = config.Get(ctx, rd.Settings(), config.ScreenThreshold); err != nil {
		return p, err
	}
	if p.Provider, err = config.Get(ctx, rd.Settings(), config.ScreenProvider); err != nil {
		return p, err
	}
	p.Providers, err = rd.Providers().BearerKeyed(ctx)
	return p, err
}

// SaveScreen sets the scorer, the threshold (a number above 0 up to 1, as the page typed it) and the provider. With the backend clef the provider must be one of the keyed providers;
// with none nothing is scored, so the provider is kept as it was.
func (s *Service) SaveScreen(ctx context.Context, by contract.ActorID, backend, threshold, provider string) error {
	if err := needActor(by); err != nil {
		return err
	}
	if !slices.Contains(ScreenBackends, backend) {
		return contract.Refuse(422, "Not saved: %q is not a scorer (choose clef, or none).", backend)
	}
	t, err := strconv.ParseFloat(threshold, 64)
	if err != nil || !(t > 0 && t <= 1) {
		return contract.Refuse(422, "Not saved: the threshold is a number above 0 and up to 1 (for example 0.5), not %q.", threshold)
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r settings.Repos) error {
		if backend == "clef" {
			opts, err := r.Providers().BearerKeyed(ctx)
			if err != nil {
				return err
			}
			if provider == "" || !slices.Contains(opts, provider) {
				return contract.Refuse(422, "Not saved: choose the provider the scorer uses; %q is not a provider with a key (add an OpenRouter provider and its key under Integrations).", provider)
			}
		}
		if backend == "none" { // nothing is scored: the provider is kept as it was, and the history names the kept one
			kept, err := config.Get(ctx, r.Settings(), config.ScreenProvider)
			if err != nil {
				return err
			}
			provider = kept
		}
		for _, w := range []struct {
			k string
			v any
		}{{config.ScreenBackend.Name, backend}, {config.ScreenThreshold.Name, t}, {config.ScreenProvider.Name, provider}} {
			raw, err := json.Marshal(w.v)
			if err == nil {
				err = r.Settings().Put(ctx, w.k, raw, int64(by))
			}
			if err != nil {
				return err
			}
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "settings.screen",
			Summary: fmt.Sprintf("set the screen: scorer %s, flag from %g, provider %s", backend, t, cmp.Or(provider, "none chosen"))})
	})
}
