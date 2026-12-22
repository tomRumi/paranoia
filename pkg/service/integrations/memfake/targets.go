package memfake

import (
	"cmp"
	"context"
	"slices"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// targetRow is a row of ao.project_targets as the fake keeps it.
type targetRow struct {
	id, server int64
	project    string
	name       string
	mayChange  bool
	removed    bool
}

// PutTargetRun records that a run that is going was started with the target (its recorded plan names it): a Remove of the target is refused while one is.
func (s *Store) PutTargetRun(project, target, runKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.liveRuns = append(slices.Clone(s.st.liveRuns), liveRun{project, target, integrations.Use{Kind: integrations.UseLiveRun, Name: runKey, Project: project, Href: "/runs/" + runKey}})
}

// liveRun is a run that is going and was started with a target of a project.
type liveRun struct {
	project, target string
	use             integrations.Use
}

type targets repos

func (t targets) view(st *state, row targetRow) (integrations.Target, bool) {
	sv, ok := st.servers[row.server]
	if !ok {
		return integrations.Target{}, false
	}
	return integrations.Target{ID: row.id, Project: row.project, Name: row.name, MayChange: row.mayChange, Server: toolServers(t).out(st, sv)}, true
}

func (t targets) List(ctx context.Context, project string) ([]integrations.Target, error) {
	var out []integrations.Target
	var missing bool
	repos(t).state(func(st *state) {
		if _, ok := st.projects[project]; !ok {
			missing = true
			return
		}
		for _, row := range st.targets {
			if row.project == project && !row.removed {
				if x, ok := t.view(st, row); ok {
					out = append(out, x)
				}
			}
		}
	})
	if missing {
		return nil, contract.Refuse(404, "There is no project %q.", project)
	}
	slices.SortFunc(out, func(a, b integrations.Target) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (t targets) Get(ctx context.Context, project, name string) (integrations.Target, error) {
	var got integrations.Target
	var found bool
	repos(t).state(func(st *state) {
		for _, row := range st.targets {
			if row.project == project && row.name == name && !row.removed {
				got, found = t.view(st, row)
			}
		}
	})
	if !found {
		return got, contract.Refuse(404, "Project %s has no target named %q.", project, name)
	}
	return got, nil
}

func taken(st *state, project, name string, except int64) bool {
	for _, r := range st.targets {
		if r.project == project && r.name == name && !r.removed && r.id != except {
			return true
		}
	}
	return false
}

func (t targets) Add(ctx context.Context, project, name string, mayChange bool, server int64) (integrations.Target, error) {
	st, err := repos(t).writer()
	if err != nil {
		return integrations.Target{}, err
	}
	if _, ok := st.projects[project]; !ok {
		return integrations.Target{}, contract.Refuse(404, "There is no project %q.", project)
	}
	if taken(st, project, name, 0) {
		return integrations.Target{}, contract.Refuse(422, "Project %s has a target named %s already; pick another name.", project, name)
	}
	if _, ok := st.servers[server]; !ok {
		return integrations.Target{}, contract.Refuse(422, "There is no tool server with id %d.", server)
	}
	for _, r := range st.targets {
		if r.project == project && r.server == server && !r.removed {
			return integrations.Target{}, contract.Refuse(422, "That tool server is a target of project %s already; one tool server serves one target.", project)
		}
	}
	st.tgtID++
	st.targets = cloneTargets(st.targets)
	st.targets[st.tgtID] = targetRow{id: st.tgtID, server: server, project: project, name: name, mayChange: mayChange}
	return t.Get(ctx, project, name)
}

func cloneTargets(m map[int64]targetRow) map[int64]targetRow {
	out := make(map[int64]targetRow, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (t targets) Update(ctx context.Context, id int64, name string, mayChange bool) error {
	st, err := repos(t).writer()
	if err != nil {
		return err
	}
	row, ok := st.targets[id]
	if !ok || row.removed {
		return contract.Refuse(404, "That target is gone.")
	}
	if taken(st, row.project, name, id) {
		return contract.Refuse(422, "Project %s has a target named %s already; pick another name.", row.project, name)
	}
	row.name, row.mayChange = name, mayChange
	st.targets = cloneTargets(st.targets)
	st.targets[id] = row
	return nil
}

func (t targets) Drop(ctx context.Context, id int64) error {
	st, err := repos(t).writer()
	if err != nil {
		return err
	}
	if row, ok := st.targets[id]; ok {
		row.removed = true
		st.targets = cloneTargets(st.targets)
		st.targets[id] = row
	}
	return nil
}

func (t targets) ProjectLiveRuns(ctx context.Context, project string) ([]integrations.Use, error) {
	var out []integrations.Use
	repos(t).state(func(st *state) {
		for _, l := range st.liveRuns {
			if l.project == project {
				out = append(out, l.use)
			}
		}
	})
	return out, nil
}

func (t targets) LiveRuns(ctx context.Context, project, name string) ([]integrations.Use, error) {
	var out []integrations.Use
	repos(t).state(func(st *state) {
		for _, l := range st.liveRuns {
			if l.project == project && l.target == name {
				out = append(out, l.use)
			}
		}
	})
	return out, nil
}

// targetUses are the targets of the server as uses of it (a project's target it is reached by), as the store's UsedBy reads them.
func targetUses(st *state, server int64) []integrations.Use {
	var out []integrations.Use
	for _, r := range st.targets {
		if r.server == server && !r.removed {
			out = append(out, integrations.Use{Kind: integrations.UseTarget, Name: r.name, Project: r.project, Href: "/projects/" + r.project + "/targets"})
		}
	}
	return out
}

// planTargets are the project's live targets as Compose reads them.
func planTargets(st *state, project string) []environment.Target {
	var out []environment.Target
	for _, r := range st.targets {
		if r.project != project || r.removed {
			continue
		}
		if sv, ok := st.servers[r.server]; ok {
			out = append(out, environment.Target{Name: r.name, Server: r.server, MayChange: r.mayChange, Address: sv.URL})
		}
	}
	slices.SortFunc(out, func(a, b environment.Target) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
