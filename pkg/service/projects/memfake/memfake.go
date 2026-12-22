// Package memfake is an in-memory projects.UnitOfWork for the service's tests. It follows the Postgres store's rules (a missing, archived or empty-slug project is a 404 refusal, a write
// outside a unit fails with integrations.ErrReadOnly, a unit that fails changes nothing). Test code only: cmd/ao must not import it.
package memfake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
)

type state struct {
	projects map[string]projects.Project // unarchived, by slug
	secrets  map[string]projects.SecretRef
	goals    map[int64][]string // goals texts a save wrote, oldest first
	history  []integrations.HistoryEntry
	switched []string // "<slug> from <from>", one per switch-on that changed a project
}

func (s state) clone() state {
	s.projects, s.secrets, s.goals = maps.Clone(s.projects), maps.Clone(s.secrets), maps.Clone(s.goals)
	for k, v := range s.goals {
		s.goals[k] = slices.Clone(v)
	}
	s.history, s.switched = slices.Clone(s.history), slices.Clone(s.switched)
	return s
}

// Store holds the state. Its zero value is not usable; call New.
type Store struct {
	do, mu sync.Mutex
	st     state
	nextID int64
	// Gaps is what the binding rule says every project lacks (the fake does not read a workflow); Asked the offers the binding rule was run with.
	Gaps  []projects.Gap
	Asked []projects.Offer
}

// New is an empty store.
func New() *Store {
	return &Store{st: state{projects: map[string]projects.Project{}, secrets: map[string]projects.SecretRef{}, goals: map[int64][]string{}}}
}

// AddProject adds an unarchived, stopped project with limits 3 and 5 and no goals.
func (s *Store) AddProject(slug string) projects.Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	p := projects.Project{ID: s.nextID, Slug: slug, MaxAgents: 3, WIPLimit: 5, Evidence: []byte(`{}`)}
	s.st.projects[slug] = p
	return p
}

// SetProject replaces a project's row (a test's way to give it a connector, goals or a running state).
func (s *Store) SetProject(p projects.Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.projects[p.Slug] = p
}

// AddSecret declares a secret at a vault path.
func (s *Store) AddSecret(name, path, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.secrets[name] = projects.SecretRef{Path: path, Kind: kind}
}

// Project is the committed row of the project.
func (s *Store) Project(slug string) projects.Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.projects[slug]
}

// History is the rows the services recorded, oldest first.
func (s *Store) History() []integrations.HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.history)
}

// Switched lists the switch-ons that changed a project, "<slug> from <from>".
func (s *Store) Switched() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.switched)
}

// Do runs fn on a copy of the state and keeps the copy only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (s *Store) Do(ctx context.Context, fn func(context.Context, projects.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	s.do.Lock()
	defer s.do.Unlock()
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	if err := fn(ctx, repos{s: s, st: &cp, write: true}); err != nil {
		return err
	}
	s.mu.Lock()
	s.st = cp
	s.mu.Unlock()
	return nil
}

// Read is the repositories on the committed state; their writes fail with integrations.ErrReadOnly.
func (s *Store) Read() projects.Repos {
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	return repos{s: s, st: &cp}
}

type repos struct {
	s     *Store
	st    *state
	write bool
}

func (r repos) History() integrations.HistoryRepo { return history(r) }
func (r repos) Projects() projects.ProjectRepo    { return projectRepo(r) }
func (r repos) Binding() projects.BindRepo        { return binding(r) }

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

type projectRepo repos

func (p projectRepo) Get(_ context.Context, slug string, _ bool) (projects.Project, error) {
	v, ok := p.st.projects[slug]
	if slug == "" || !ok {
		return v, contract.Refuse(404, "There is no project %q.", slug)
	}
	return v, nil
}

func (p projectRepo) Save(_ context.Context, v projects.Project, by int64) error {
	if !p.write {
		return integrations.ErrReadOnly
	}
	cur, ok := p.st.projects[v.Slug]
	if !ok {
		return contract.Refuse(404, "There is no project %q.", v.Slug)
	}
	if v.Goals != cur.Goals {
		p.st.goals[cur.ID] = append(p.st.goals[cur.ID], fmt.Sprintf("%s (by %d)", v.Goals, by))
	}
	v.Active = cur.Active && v.Active // only stops
	v.ID, v.System = cur.ID, cur.System
	p.st.projects[v.Slug] = v
	return nil
}

func (p projectRepo) SwitchOn(_ context.Context, v projects.Project, by int64, from string) (bool, error) {
	if !p.write {
		return false, integrations.ErrReadOnly
	}
	cur := p.st.projects[v.Slug]
	if cur.Active {
		return false, nil
	}
	cur.Active = true
	p.st.projects[v.Slug] = cur
	p.st.switched = append(p.st.switched, v.Slug+" from "+from)
	p.st.history = append(p.st.history, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "project.settings", ProjectID: &cur.ID, Summary: "switched " + v.Slug + " on from " + from})
	return true, nil
}

func (p projectRepo) GoalsVersions(_ context.Context, id int64, n int) ([]projects.VersionRow, error) {
	var out []projects.VersionRow
	for i, g := range p.st.goals[id] {
		out = append([]projects.VersionRow{{Version: i + 1, Note: g}}, out...)
	}
	return out[:min(n, len(out))], nil
}

func (p projectRepo) SecretRef(_ context.Context, name string) (projects.SecretRef, bool, error) {
	v, ok := p.st.secrets[name]
	return v, ok, nil
}

type binding repos

func (b binding) Gaps(_ context.Context, _ string, o projects.Offer) ([]projects.Gap, error) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	b.s.Asked = append(b.s.Asked, o)
	return slices.Clone(b.s.Gaps), nil
}

// Connectors is the broker's side: a fixed list of installed connectors and what the project's own connector offers.
type Connectors struct {
	List    []integrations.InstalledConnector
	Err     error // what Installed answers instead of the list
	Offers  projects.Offer
	AskedOf []string // the slugs Offer was asked about
	Listed  int      // how often the list was asked for
	Hook    func()   // runs when the list is asked for: a test's way to change a project while the broker answers
}

// Installed is the list.
func (c *Connectors) Installed(context.Context) ([]integrations.InstalledConnector, error) {
	c.Listed++
	if c.Hook != nil {
		c.Hook()
	}
	return c.List, c.Err
}

// Offer is Offers.
func (c *Connectors) Offer(_ context.Context, slug string) projects.Offer {
	c.AskedOf = append(c.AskedOf, slug)
	return c.Offers
}
