// Package memfake is an in-memory integrations.UnitOfWork for the services' tests. It follows the Postgres store's rules (RunContract holds
// both to one table of cases). Test code only: cmd/ao must not import it.
package memfake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// Store holds the state. Its zero value is not usable; call New.
type Store struct {
	do sync.Mutex // one unit of work at a time
	mu sync.Mutex // guards st
	st state
}

type state struct {
	actors           map[int64]bool
	settings         map[string][]byte
	history          []integrations.HistoryEntry
	lastID           int64
	creds            map[int64]integrations.Credential // every row, a removed one too: what a version names still shows its name
	gone             map[int64]bool                    // the removed rows (removed_at): not listed, not found by name or id, not picked
	credID           int64
	projects         map[string]integrations.Scope
	projID           int64
	uses             map[int64][]integrations.Use
	system           int64 // the seed's actor (SetSystem)
	servers          map[int64]server
	srvID            int64
	srvUses          map[int64][]integrations.Use
	envs             map[string]envRow
	wf               map[string][]environment.WorkflowNode // a project's current workflow
	roles            map[string]environment.AgentRole      // an agent's current version, by name
	runs             map[int64]environment.Recorded        // what each run's grant recorded (runs.plan)
	imageChecks      map[string]*environment.ImageCheck    // what an image was found to hold, by digest (ao.image_checks); a missing key: never checked
	folderIncomplete map[string]bool                       // projects whose memory or vault folder is not made
	imageBuilds      map[string]*environment.ImageBuild    // the failed build that bears on a project's image
	imageNeeds       []string                              // what the installed harnesses need in an image
	prov             provState
	src              srcState
	hosts            hostState
	targets          map[int64]targetRow // project_targets, by id; replaced whole on a write (cloneTargets)
	tgtID            int64
	liveRuns         []liveRun // runs that are going and were started with a target (PutLiveRun)
}

func (s state) clone() state {
	s.actors = maps.Clone(s.actors)
	s.settings = maps.Clone(s.settings)
	s.history = slices.Clone(s.history)
	s.creds = maps.Clone(s.creds)
	s.gone = maps.Clone(s.gone)
	s.projects = maps.Clone(s.projects)
	s.uses = maps.Clone(s.uses)       // a use list is replaced, never appended in place (PutUse, RemoveEntry)
	s.servers = maps.Clone(s.servers) // a server is replaced whole (Save), its maps and slices cloned on the way in and out
	s.srvUses = maps.Clone(s.srvUses)
	s.envs = maps.Clone(s.envs) // an environment is replaced whole (Save), its lists cloned on the way in and out
	s.wf = maps.Clone(s.wf)
	s.roles = maps.Clone(s.roles)
	s.runs = maps.Clone(s.runs)
	s.imageChecks = maps.Clone(s.imageChecks) // a check is replaced whole (PutImageCheck)
	s.prov = s.prov.clone()
	s.src = s.src.clone()
	s.hosts = s.hosts.clone()
	return s
}

// New is an empty store in which the given actors exist.
func New(actors ...int64) *Store {
	s := &Store{st: state{actors: map[int64]bool{}, settings: map[string][]byte{}, creds: map[int64]integrations.Credential{}, gone: map[int64]bool{}, projects: map[string]integrations.Scope{}, uses: map[int64][]integrations.Use{},
		servers: map[int64]server{}, srvUses: map[int64][]integrations.Use{}, envs: map[string]envRow{}, wf: map[string][]environment.WorkflowNode{}, roles: map[string]environment.AgentRole{}, runs: map[int64]environment.Recorded{}, imageChecks: map[string]*environment.ImageCheck{}, prov: newProvState(), src: newSrcState(), hosts: newHostState()}}
	for _, a := range actors {
		s.st.actors[a] = true
	}
	return s
}

// PutSetting sets a setting's raw JSON value, as a row of ao.settings.
func (s *Store) PutSetting(name, raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.settings[name] = []byte(raw)
}

// Do runs fn on a copy of the state and keeps the copy only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (s *Store) Do(ctx context.Context, fn func(context.Context, integrations.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.do.Lock()
	defer s.do.Unlock()
	s.mu.Lock()
	cp := s.st.clone()
	s.mu.Unlock()
	if err := fn(ctx, repos{st: &cp}); err != nil {
		return err
	}
	s.mu.Lock()
	s.st = cp
	s.mu.Unlock()
	return nil
}

// Read is the repositories on the committed state, read at each call as a pool would; their writes fail with integrations.ErrReadOnly.
func (s *Store) Read() integrations.Repos { return repos{committed: s} }

// repos is bound to a unit of work's copy (st), or, for Read, to the committed state.
type repos struct {
	st        *state
	committed *Store
}

func (r repos) state(f func(*state)) {
	if r.committed == nil {
		f(r.st)
		return
	}
	r.committed.mu.Lock()
	defer r.committed.mu.Unlock()
	f(&r.committed.st)
}

// writer is the one gate of every write: the unit's copy, or ErrReadOnly for Read's repositories.
func (r repos) writer() (*state, error) {
	if r.committed != nil {
		return nil, integrations.ErrReadOnly
	}
	return r.st, nil
}

func (r repos) History() integrations.HistoryRepo          { return history(r) }
func (r repos) Settings() integrations.SettingsRepo        { return settings(r) }
func (r repos) Credentials() integrations.CredentialRepo   { return credentials(r) }
func (r repos) Projects() integrations.ProjectsRepo        { return projects(r) }
func (r repos) ToolServers() integrations.ToolServerRepo   { return toolServers(r) }
func (r repos) Providers() integrations.ProviderRepo       { return providers(r) }
func (r repos) SkillSources() integrations.SkillSourceRepo { return skillSources(r) }
func (r repos) CodeHosts() integrations.CodeHostRepo       { return codeHosts(r) }
func (r repos) Environments() integrations.EnvironmentRepo { return environments(r) }
func (r repos) Targets() integrations.TargetRepo           { return targets(r) }

type history repos

func (h history) Record(ctx context.Context, e integrations.HistoryEntry) error {
	st, err := repos(h).writer()
	if err != nil {
		return err
	}
	if err := e.Validate(); err != nil {
		return err
	}
	if !st.actors[e.Actor] {
		return fmt.Errorf("actor %d does not exist", e.Actor)
	}
	st.lastID++
	e.ID = st.lastID
	e.Before, e.After = slices.Clone(e.Before), slices.Clone(e.After)
	st.history = append(st.history, e)
	return nil
}

func (h history) Recent(ctx context.Context, n int) ([]integrations.HistoryEntry, error) {
	var out []integrations.HistoryEntry
	repos(h).state(func(st *state) {
		for i := len(st.history) - 1; i >= 0 && len(out) < n; i-- {
			out = append(out, st.history[i])
		}
	})
	return out, nil
}

type settings repos

func (s settings) Lookup(ctx context.Context, name string) ([]byte, bool, error) {
	var v []byte
	var ok bool
	repos(s).state(func(st *state) { v, ok = st.settings[name] })
	return slices.Clone(v), ok, nil
}
