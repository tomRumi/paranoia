// Package memfake is an in-memory agents.UnitOfWork for the service's tests. It follows the Postgres store's rules (a missing agent or project is a 404 refusal, a write outside a unit
// fails with integrations.ErrReadOnly). Test code only: cmd/ao must not import it.
package memfake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
)

type instr struct {
	project int64 // 0: the common rules
	agents.VersionRow
	Text string
}

type state struct {
	providers map[string]agents.Provider
	models    map[string][]string // provider -> enabled models
	harnesses map[string]agents.Harness
	hver      map[string]string
	agents    map[string][]agents.Version // by name, oldest first; the last is current
	projects  map[string]int64            // unarchived projects, by slug
	instr     []instr
	role      map[string]string // agent -> move role
	summary   map[string]string // agent -> role summary
	archived  map[string]bool   // archived agents keep their name
	made      int64             // agents Create made
	history   []integrations.HistoryEntry
}

func (s state) clone() state {
	s.providers, s.models, s.harnesses, s.hver, s.projects = maps.Clone(s.providers), maps.Clone(s.models), maps.Clone(s.harnesses), maps.Clone(s.hver), maps.Clone(s.projects)
	s.agents, s.role, s.summary, s.archived = maps.Clone(s.agents), maps.Clone(s.role), maps.Clone(s.summary), maps.Clone(s.archived)
	s.instr, s.history = slices.Clone(s.instr), slices.Clone(s.history)
	return s
}

// Store holds the state. Its zero value is not usable; call New.
type Store struct {
	do, mu sync.Mutex
	st     state
	nextID int64
}

// New is an empty store.
func New() *Store {
	return &Store{st: state{providers: map[string]agents.Provider{}, models: map[string][]string{}, harnesses: map[string]agents.Harness{}, hver: map[string]string{}, agents: map[string][]agents.Version{}, projects: map[string]int64{}, role: map[string]string{}, summary: map[string]string{}, archived: map[string]bool{}}}
}

// AddProvider adds a provider with its enabled models.
func (s *Store) AddProvider(name, auth string, enabled bool, models ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.st.providers[name] = agents.Provider{ID: s.nextID, Name: name, Auth: auth, Enabled: enabled}
	s.st.models[name] = slices.Clone(models)
}

// AddHarness adds a current harness; auth lists the sign-in kinds its manifest accepts.
func (s *Store) AddHarness(name string, proven bool, auth ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.harnesses[name], s.st.hver[name] = agents.Harness{Proven: proven, Auth: auth}, "1.0"
}

// AddAgent adds an agent at version 1 on the provider named, with these instructions.
func (s *Store) AddAgent(name, provider, model, harness, instructions string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	p := s.st.providers[provider]
	s.st.agents[name] = []agents.Version{{AgentID: s.nextID, Name: name, Version: 1, Instructions: instructions, ProviderID: p.ID, Provider: p.Name, Model: model, Effort: "medium", Harness: harness,
		Permissions: contract.Perms{Fields: map[string]string{}, Actions: map[string]bool{}}}}
}

// SetRole sets an agent's move role.
func (s *Store) SetRole(name, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.role[name] = role
}

// RoleOf and SummaryOf are the move role and the role summary an agent was made with.
func (s *Store) RoleOf(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.role[name]
}

func (s *Store) SummaryOf(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.summary[name]
}

// AddArchived adds an archived agent: it is not listed and has no current version, but its name is taken.
func (s *Store) AddArchived(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.archived[name] = true
}

// AddProject adds an unarchived project.
func (s *Store) AddProject(slug string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.st.projects[slug] = s.nextID
	return s.nextID
}

// ProjectID is the id AddProject gave.
func (s *Store) ProjectID(slug string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.projects[slug]
}

// Versions are all saved versions of an agent, oldest first.
func (s *Store) Versions(name string) []agents.Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.agents[name])
}

// History is the rows the services recorded, oldest first.
func (s *Store) History() []integrations.HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.history)
}

// Instructions are the texts saved for a project (slug "": the common rules), oldest first.
func (s *Store) Instructions(slug string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, i := range s.st.instr {
		if i.project == s.st.projects[slug] {
			out = append(out, i.Text)
		}
	}
	return out
}

// Do runs fn on a copy of the state and keeps the copy only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (s *Store) Do(ctx context.Context, fn func(context.Context, agents.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	s.do.Lock()
	defer s.do.Unlock()
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	if err := fn(ctx, repos{st: &cp, write: true}); err != nil {
		return err
	}
	s.mu.Lock()
	s.st = cp
	s.mu.Unlock()
	return nil
}

// Read is the repositories on the committed state; their writes fail with integrations.ErrReadOnly.
func (s *Store) Read() agents.Repos {
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	return repos{st: &cp}
}

type repos struct {
	st    *state
	write bool
}

func (r repos) History() integrations.HistoryRepo { return history(r) }
func (r repos) Agents() agents.AgentRepo          { return agentRepo(r) }
func (r repos) Instructions() agents.InstructionRepo {
	return instrRepo(r)
}

type history repos

func (h history) Record(_ context.Context, e integrations.HistoryEntry) error {
	if !h.write {
		return integrations.ErrReadOnly
	}
	if err := e.Validate(); err != nil {
		return err
	}
	h.st.history = append(h.st.history, e)
	return nil
}

func (h history) Recent(_ context.Context, n int) ([]integrations.HistoryEntry, error) {
	out := slices.Clone(h.st.history)
	slices.Reverse(out)
	return out[:min(n, len(out))], nil
}

type agentRepo repos

func (a agentRepo) Current(_ context.Context, name string) (agents.Version, error) {
	vs := a.st.agents[name]
	if len(vs) == 0 || a.st.archived[name] {
		return agents.Version{}, contract.Refuse(404, "There is no agent %q.", name)
	}
	v := vs[len(vs)-1]
	v.Skills = slices.Clone(v.Skills)
	return v, nil
}

func (a agentRepo) Save(_ context.Context, v agents.Version, by int64) error {
	if !a.write {
		return integrations.ErrReadOnly
	}
	if by <= 0 {
		return fmt.Errorf("a version needs the actor who made it")
	}
	if cur := a.st.agents[v.Name]; (len(cur) == 0 && v.Version != 1) || (len(cur) > 0 && cur[len(cur)-1].Version+1 != v.Version) {
		return fmt.Errorf("version %d is not the next of agent %s", v.Version, v.Name)
	}
	v.Skills = slices.Clone(v.Skills)
	a.st.agents[v.Name] = append(slices.Clone(a.st.agents[v.Name]), v)
	return nil
}

func (a agentRepo) NameUse(_ context.Context, name string) (string, error) {
	switch {
	case a.st.archived[name]:
		return agents.UseArchived, nil
	case len(a.st.agents[name]) > 0:
		return agents.UseAgent, nil
	}
	return "", nil
}

func (a agentRepo) Create(_ context.Context, name, summary, role string) (int64, error) {
	if !a.write {
		return 0, integrations.ErrReadOnly
	}
	a.st.made++
	a.st.role[name], a.st.summary[name] = role, summary
	return 1_000_000 + a.st.made, nil // ids of created agents do not meet the ones AddAgent gives
}

func (a agentRepo) List(ctx context.Context) ([]agents.Summary, error) {
	var out []agents.Summary
	for n, vs := range a.st.agents {
		if v := vs[len(vs)-1]; !a.st.archived[n] {
			out = append(out, agents.Summary{Name: n, RoleSummary: a.st.summary[n], MoveRole: a.st.role[n], Provider: v.Provider, Model: v.Model, Harness: v.Harness, Version: v.Version, ModelFamily: v.ModelFamily, Label: v.Model, TokenExposed: v.AcceptTokenExposure && a.tokenInContainer(ctx, v.ProviderID)})
		}
	}
	slices.SortFunc(out, func(x, y agents.Summary) int { return strings.Compare(x.Name, y.Name) })
	return out, nil
}

func (a agentRepo) tokenInContainer(ctx context.Context, providerID int64) bool {
	p, ok, _ := a.ProviderByID(ctx, providerID)
	return ok && integrations.TokenInContainer(integrations.AuthKind(p.Auth))
}

func (a agentRepo) MoveRoleOf(_ context.Context, name string) (string, error) {
	return a.st.role[name], nil
}

func (a agentRepo) MoveRoles(context.Context) ([]string, error) {
	var out []string
	for n, r := range a.st.role {
		if r != "" && !a.st.archived[n] && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (a agentRepo) Versions(_ context.Context, name string, n int) ([]agents.VersionRow, error) {
	var out []agents.VersionRow
	for _, v := range slices.Backward(a.st.agents[name]) {
		out = append(out, agents.VersionRow{Version: v.Version, Who: "actor", Note: v.Note})
	}
	return out[:min(n, len(out))], nil
}

func (a agentRepo) ProviderByName(_ context.Context, name string) (agents.Provider, bool, error) {
	p, ok := a.st.providers[name]
	return p, ok, nil
}

func (a agentRepo) ProviderByID(_ context.Context, id int64) (agents.Provider, bool, error) {
	for _, p := range a.st.providers {
		if p.ID == id {
			return p, true, nil
		}
	}
	return agents.Provider{}, false, nil
}

func (a agentRepo) EnabledProviders(context.Context) ([]agents.Provider, error) {
	var out []agents.Provider
	for _, p := range a.st.providers {
		if p.Enabled {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(x, y agents.Provider) int { return strings.Compare(x.Name, y.Name) })
	return out, nil
}

func (a agentRepo) ChatEnv(context.Context) (string, error) { return "", nil }

func (a agentRepo) EnabledModels(_ context.Context, provider string) ([]string, error) {
	out := slices.Clone(a.st.models[provider])
	sort.Strings(out)
	return out, nil
}

func (a agentRepo) ModelOwners(_ context.Context, model string) (string, error) {
	var names []string
	for p, ms := range a.st.models {
		if slices.Contains(ms, model) {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", "), nil
}

func (a agentRepo) Harness(_ context.Context, name string) (*agents.Harness, error) {
	h, ok := a.st.harnesses[name]
	if !ok {
		return nil, nil
	}
	return &h, nil
}

func (a agentRepo) ProvenHarnesses(_ context.Context, provider string) ([]agents.HarnessOpt, error) {
	auth := a.st.providers[provider].Auth
	var out []agents.HarnessOpt
	for n, h := range a.st.harnesses {
		if h.Proven {
			out = append(out, agents.HarnessOpt{Name: n, Version: a.st.hver[n], Works: auth != "" && integrations.Accepts(h.Auth, auth), Named: slices.Contains(h.Auth, auth)})
		}
	}
	slices.SortFunc(out, func(x, y agents.HarnessOpt) int { return strings.Compare(x.Name, y.Name) })
	return out, nil
}

type instrRepo repos

func (instrRepo) Lock(context.Context) error { return nil } // a unit of work is one at a time

func (i instrRepo) Latest(_ context.Context, project *int64) (string, int, error) {
	for _, x := range slices.Backward(i.st.instr) {
		if x.project == pid(project) {
			return x.Text, x.Version, nil
		}
	}
	return "", 0, nil
}

func pid(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (i instrRepo) Add(_ context.Context, project *int64, version int, text, note string, by int64) error {
	if !i.write {
		return integrations.ErrReadOnly
	}
	_, last, _ := i.Latest(nil, project)
	if version != last+1 {
		return fmt.Errorf("version %d is not the next instruction version", version)
	}
	i.st.instr = append(i.st.instr, instr{project: pid(project), VersionRow: agents.VersionRow{Version: version, Who: "actor", Note: note}, Text: text})
	return nil
}

func (i instrRepo) Versions(_ context.Context, project *int64, n int) ([]agents.VersionRow, error) {
	var out []agents.VersionRow
	for _, x := range slices.Backward(i.st.instr) {
		if x.project == pid(project) {
			out = append(out, x.VersionRow)
		}
	}
	return out[:min(n, len(out))], nil
}

func (i instrRepo) Project(_ context.Context, slug string) (int64, error) {
	id, ok := i.st.projects[slug]
	if !ok {
		return 0, contract.Refuse(404, "There is no project %q.", slug)
	}
	return id, nil
}
