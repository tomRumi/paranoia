package memfake

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
)

// envRow is an environment as the fake keeps it: its current version and the list of its versions, newest last.
type envRow struct {
	cur      environment.Current
	versions []environment.VersionRow
}

// cloneEnv is c with its lists and map copied, so a reader never shares the fake's.
func cloneEnv(c environment.Current) environment.Current {
	c.Image.Carried = append([]string{}, c.Image.Carried...)
	c.Egress, c.Files = append([]environment.EgressRow{}, c.Egress...), append([]environment.FileUse{}, c.Files...)
	c.Extra, c.Skills = append([]int64{}, c.Extra...), append([]string{}, c.Skills...)
	c.CacheFolders = append([]string{}, c.CacheFolders...)
	c.Slots = maps.Clone(c.Slots)
	if c.Slots == nil {
		c.Slots = map[string]environment.SlotAnswer{}
	}
	return c
}

// env is the environment of that name, or a new one of project ("" = the template) at version 1, as the template and store.GiveProjectEnv make it.
func (st *state) env(name, project string) envRow {
	if e, ok := st.envs[name]; ok {
		e.cur = cloneEnv(e.cur)
		return e
	}
	kind := environment.KindProject
	if project == "" {
		kind = environment.KindTemplate
	}
	cur := cloneEnv(environment.Current{Name: name, Kind: kind, Project: project, Version: 1, Image: environment.Image{Ref: "localhost/test", Digest: "sha256:test"},
		Limits: environment.Limits{Memory: "2g", CPUs: 2, Pids: 256, StateMB: 512}, Egress: []environment.EgressRow{}, Files: []environment.FileUse{}, Extra: []int64{}, Skills: []string{}, CacheFolders: []string{}})
	return envRow{cur: cur, versions: []environment.VersionRow{{Version: 1, Note: "made", Image: cur.Image.Ref}}}
}

// PutWorkflow sets the agent and gate nodes of the project's current workflow (the project is made when it does not exist).
func (s *Store) PutWorkflow(slug string, nodes []environment.WorkflowNode) {
	s.PutProject(slug)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.wf[slug] = slices.Clone(nodes)
}

// PutAgentRole sets the current version of the agent of that name, as the Environment form reads it.
func (s *Store) PutAgentRole(a environment.AgentRole) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.Skills = slices.Clone(a.Skills)
	s.st.roles[a.Name] = a
}

type environments repos

func (e environments) Get(ctx context.Context, name string) (environment.Current, error) {
	var c environment.Current
	var ok bool
	repos(e).state(func(st *state) {
		var r envRow
		if r, ok = st.envs[name]; ok {
			c = cloneEnv(r.cur)
		}
	})
	if !ok {
		return c, contract.Refuse(404, "There is no environment %q with a saved version.", name)
	}
	return c, nil
}

func (e environments) OfProject(ctx context.Context, slug string) (string, error) {
	var name string
	repos(e).state(func(st *state) {
		for n, r := range st.envs {
			if r.cur.Kind == environment.KindProject && r.cur.Project == slug {
				name = n
			}
		}
	})
	if name == "" {
		return "", contract.Refuse(404, "The project %s has no environment of its own.", slug)
	}
	return name, nil
}

func (e environments) OfSystem(ctx context.Context) (string, error) {
	var name string
	repos(e).state(func(st *state) {
		for n, r := range st.envs {
			if r.cur.ProjectKind == environment.SystemProject {
				name = n
			}
		}
	})
	if name == "" {
		return "", contract.Refuse(404, "This app has no system project with an environment.")
	}
	return name, nil
}

func (e environments) Versions(ctx context.Context, name string, n int) ([]environment.VersionRow, error) {
	var out []environment.VersionRow
	repos(e).state(func(st *state) {
		vs := st.envs[name].versions
		for i := len(vs) - 1; i >= 0 && len(out) < n; i-- {
			out = append(out, vs[i])
		}
	})
	return out, nil
}

func (e environments) Workflow(ctx context.Context, project string) ([]environment.WorkflowNode, []environment.AgentRole, error) {
	var nodes []environment.WorkflowNode
	var agents []environment.AgentRole
	var ok bool
	repos(e).state(func(st *state) {
		if _, ok = st.projects[project]; !ok {
			return
		}
		seen := map[string]bool{}
		for _, n := range st.wf[project] {
			n.Slots = slices.Clone(n.Slots)
			nodes = append(nodes, n)
			if a, has := st.roles[n.Agent]; has && !seen[n.Agent] {
				seen[n.Agent] = true
				a.Skills = slices.Clone(a.Skills)
				agents = append(agents, a)
			}
		}
	})
	if !ok {
		return nil, nil, contract.Refuse(404, "There is no project %s.", project)
	}
	slices.SortFunc(agents, func(a, b environment.AgentRole) int { return cmp.Compare(a.Name, b.Name) })
	return nodes, agents, nil
}

func (e environments) Save(ctx context.Context, by int64, name string, base int, ch environment.Change) (int, error) {
	st, err := repos(e).writer()
	if err != nil {
		return 0, err
	}
	r, ok := st.envs[name]
	switch {
	case !ok:
		return 0, contract.Refuse(404, "There is no environment %q.", name)
	case !st.actors[by]:
		return 0, fmt.Errorf("actor %d does not exist", by)
	case base != r.cur.Version:
		return 0, contract.Refuse(409, "Not saved: version %d was saved meanwhile. Reload to see it, then make your change again.", r.cur.Version)
	}
	c := cloneEnv(r.cur)
	c.Version++
	c.Limits, c.Browser, c.Dangerous, c.Note = ch.Limits, ch.Browser, ch.Dangerous, ch.Note
	c.Egress, c.Files, c.Extra, c.Skills, c.Slots = ch.Egress, ch.Files, ch.Extra, ch.Skills, ch.Slots
	c.CacheFolders, c.CacheCommand = append([]string{}, ch.CacheFolders...), ch.CacheCommand
	if p := ch.Pin; p != nil {
		c.Image.Ref, c.Image.Digest = p.Ref, p.Digest
		if len(p.Tools) > 0 {
			c.Image.Carried = p.Tools
		}
		c.Browser = c.Browser || p.Browser
	}
	r.cur = cloneEnv(c)
	r.versions = append(slices.Clone(r.versions), environment.VersionRow{Version: c.Version, Who: fmt.Sprint(by), Note: c.Note, Image: c.Image.Ref})
	st.envs[name] = r
	return c.Version, nil
}
