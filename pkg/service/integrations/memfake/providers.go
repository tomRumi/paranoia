package memfake

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// provState is ao.providers and ao.provider_models in memory, with the agent versions that hold a provider's model (a foreign key in Postgres).
type provState struct {
	rows   map[int64]integrations.Provider // Key, Models and Pairs are not kept here
	keys   map[int64]int64                 // provider id -> its key's credential id (providers.secret_ref_id)
	models map[int64][]integrations.Model  // by provider id, in no order
	agents map[int64]map[string][]string   // provider id -> model -> agents with a version on it
	live   map[int64]map[string][]string   // provider id -> model -> runs that are going on it
	harn   []integrations.Harness          // the current harness versions (replaced whole by PutHarness)
	id     int64
}

func newProvState() provState {
	return provState{rows: map[int64]integrations.Provider{}, keys: map[int64]int64{}, models: map[int64][]integrations.Model{}, agents: map[int64]map[string][]string{}}
}

func (p provState) clone() provState {
	p.rows, p.keys = maps.Clone(p.rows), maps.Clone(p.keys)
	p.models = maps.Clone(p.models) // a model list is replaced, never changed in place
	p.agents = maps.Clone(p.agents) // replaced whole by PutAgentVersion
	p.live = maps.Clone(p.live)     // replaced whole by PutLiveRun
	return p
}

// PutAgentVersion records that agent has a version on the provider's model, as an ao.agent_versions row would (it blocks removing the model and the provider).
func (s *Store) PutAgentVersion(providerID int64, model, agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string][]string{}
	for k, v := range s.st.prov.agents[providerID] {
		m[k] = slices.Clone(v)
	}
	m[model] = append(m[model], agent)
	s.st.prov.agents[providerID] = m
}

// ReleaseAgent records that the agent's current version is no longer on any provider's model listed here, as a next version on another provider would.
func (s *Store) ReleaseAgent(agent string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, byModel := range s.st.prov.agents {
		m := map[string][]string{}
		for k, v := range byModel {
			m[k] = slices.DeleteFunc(slices.Clone(v), func(a string) bool { return a == agent })
		}
		s.st.prov.agents[id] = m
	}
}

// PutLiveRun records that a run that is going has started on the provider's model, as an ao.runs row in status running would.
func (s *Store) PutLiveRun(providerID int64, model, run string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string][]string{}
	for k, v := range s.st.prov.live[providerID] {
		m[k] = slices.Clone(v)
	}
	m[model] = append(m[model], run)
	if s.st.prov.live == nil {
		s.st.prov.live = map[int64]map[string][]string{}
	}
	s.st.prov.live[providerID] = m
}

// ClearProviderLiveRuns ends the runs that were going on the provider.
func (s *Store) ClearProviderLiveRuns(providerID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.st.prov.live, providerID)
}

// PutHarness records a current harness version, as an ao.harness_versions row with is_current would (one per name).
func (s *Store) PutHarness(h integrations.Harness) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hs := slices.DeleteFunc(slices.Clone(s.st.prov.harn), func(x integrations.Harness) bool { return x.Name == h.Name })
	h.Auth = slices.Clone(h.Auth)
	s.st.prov.harn = append(hs, h)
}

type providers repos

func (p providers) fill(st *state, pv integrations.Provider) integrations.Provider {
	pv.ModuleConfig = maps.Clone(pv.ModuleConfig)
	pv.EgressHosts = slices.Clone(pv.EgressHosts)
	if pv.ModuleConfig == nil {
		pv.ModuleConfig = map[string]any{}
	}
	if id, ok := st.prov.keys[pv.ID]; ok {
		c := credentials(p).withScope(st, st.creds[id])
		pv.Key = &c
	}
	ms := slices.Clone(st.prov.models[pv.ID])
	for i := range ms {
		ms[i].UsedBy = len(st.prov.agents[pv.ID][ms[i].ID])
	}
	slices.SortFunc(ms, func(a, b integrations.Model) int { return cmp.Compare(a.ID, b.ID) })
	pv.Models = ms
	return pv
}

func (p providers) List(ctx context.Context) ([]integrations.Provider, error) {
	var out []integrations.Provider
	repos(p).state(func(st *state) {
		for _, pv := range st.prov.rows {
			out = append(out, p.fill(st, pv))
		}
	})
	slices.SortFunc(out, func(a, b integrations.Provider) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (p providers) Get(ctx context.Context, name string) (integrations.Provider, error) {
	var got integrations.Provider
	found := false
	repos(p).state(func(st *state) {
		for _, pv := range st.prov.rows {
			if pv.Name == name {
				got, found = p.fill(st, pv), true
			}
		}
	})
	if !found {
		return got, contract.Refuse(404, "There is no model provider %q.", name)
	}
	return got, nil
}

func (p providers) Create(ctx context.Context, pv integrations.Provider) (integrations.Provider, error) {
	st, err := repos(p).writer()
	if err != nil {
		return pv, err
	}
	for _, have := range st.prov.rows {
		if have.Name == pv.Name {
			return pv, contract.Refuse(422, "A model provider named %s already exists; pick another name.", pv.Name)
		}
	}
	st.prov.id++
	pv.ID, pv.Key, pv.Models, pv.Pairs, pv.LastCheck = st.prov.id, nil, nil, nil, integrations.Check{}
	pv.ModuleConfig, pv.EgressHosts = maps.Clone(pv.ModuleConfig), slices.Clone(pv.EgressHosts)
	st.prov.rows[pv.ID] = pv
	return p.fill(st, pv), nil
}

// change runs f on the provider id, or refuses as an UPDATE that matched no row.
func (p providers) change(id int64, f func(st *state, pv *integrations.Provider) error) error {
	st, err := repos(p).writer()
	if err != nil {
		return err
	}
	pv, ok := st.prov.rows[id]
	if !ok {
		return contract.Refuse(404, "There is no such model provider.")
	}
	if err := f(st, &pv); err != nil {
		return err
	}
	st.prov.rows[id] = pv
	return nil
}

func (p providers) SetKey(ctx context.Context, id, credID int64) error {
	return p.change(id, func(st *state, _ *integrations.Provider) error {
		if _, ok := st.creds[credID]; !ok {
			return contract.Refuse(422, "There is no credential with id %d.", credID) // Postgres: a foreign key
		}
		st.prov.keys[id] = credID
		return nil
	})
}

func (p providers) SetEnabled(ctx context.Context, id int64, on bool) error {
	return p.change(id, func(_ *state, pv *integrations.Provider) error { pv.Enabled = on; return nil })
}

func (p providers) RecordCheck(ctx context.Context, id int64, c integrations.Check) error {
	return p.change(id, func(_ *state, pv *integrations.Provider) error { pv.LastCheck = c; return nil })
}

func (p providers) SetEgress(ctx context.Context, id int64, hosts []string) error {
	return p.change(id, func(_ *state, pv *integrations.Provider) error { pv.EgressHosts = slices.Clone(hosts); return nil })
}

func (p providers) Harnesses(ctx context.Context) ([]integrations.Harness, error) {
	var out []integrations.Harness
	repos(p).state(func(st *state) {
		for _, h := range st.prov.harn {
			h.Auth = slices.Clone(h.Auth)
			out = append(out, h)
		}
	})
	slices.SortFunc(out, func(a, b integrations.Harness) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (p providers) PutModel(ctx context.Context, id int64, m integrations.Model) error {
	return p.change(id, func(st *state, _ *integrations.Provider) error {
		m.UsedBy = 0
		ms := slices.Clone(st.prov.models[id])
		if i := slices.IndexFunc(ms, func(x integrations.Model) bool { return x.ID == m.ID }); i >= 0 {
			ms[i] = m
		} else {
			ms = append(ms, m)
		}
		st.prov.models[id] = ms
		return nil
	})
}

func (p providers) RemoveModel(ctx context.Context, id int64, model string) error {
	return p.change(id, func(st *state, _ *integrations.Provider) error {
		ms := st.prov.models[id]
		i := slices.IndexFunc(ms, func(x integrations.Model) bool { return x.ID == model })
		if i < 0 {
			return contract.Refuse(404, "The provider has no model %s.", model)
		}
		st.prov.models[id] = slices.Delete(slices.Clone(ms), i, i+1)
		return nil
	})
}

func (p providers) UsedBy(ctx context.Context, id int64, model string) ([]integrations.Use, error) {
	var names []string
	repos(p).state(func(st *state) {
		for m, as := range st.prov.agents[id] {
			for _, a := range as {
				if (model == "" || m == model) && !slices.Contains(names, a) {
					names = append(names, a)
				}
			}
		}
	})
	slices.Sort(names)
	var out []integrations.Use
	for _, n := range names {
		out = append(out, integrations.Use{Kind: integrations.UseAgent, Name: n, Href: "/agents/" + n + "/config"})
	}
	return out, nil
}

func (p providers) LiveRuns(ctx context.Context, id int64, model string) ([]integrations.Use, error) {
	var out []integrations.Use
	repos(p).state(func(st *state) {
		for m, rs := range st.prov.live[id] {
			if model != "" && m != model {
				continue
			}
			for _, r := range rs {
				out = append(out, integrations.Use{Kind: integrations.UseLiveRun, Name: r, Href: "/runs/" + r})
			}
		}
	})
	slices.SortFunc(out, func(a, b integrations.Use) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (p providers) Remove(ctx context.Context, id int64) error {
	st, err := repos(p).writer()
	if err != nil {
		return err
	}
	if _, ok := st.prov.rows[id]; !ok {
		return contract.Refuse(404, "There is no such model provider.")
	}
	delete(st.prov.rows, id)
	delete(st.prov.keys, id)
	delete(st.prov.models, id)
	delete(st.prov.agents, id)
	return nil
}

// providerUses is the providers that name the credential id as their key, as Use rows (the store's UsedBy reads providers.secret_ref_id).
func providerUses(st *state, id int64) []integrations.Use {
	var out []integrations.Use
	for pid, kid := range st.prov.keys {
		if kid == id {
			n := st.prov.rows[pid].Name
			out = append(out, integrations.Use{Kind: integrations.UseProvider, Name: n, Href: "/integrations/providers/" + n})
		}
	}
	slices.SortFunc(out, func(a, b integrations.Use) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
