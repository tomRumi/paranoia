package memfake

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// PutRecorded sets what the grant recorded on run (runs.plan; Plan nil: a run from before plans were recorded).
func (s *Store) PutRecorded(run int64, r environment.Recorded) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.runs[run] = r
}

// agentID is the fake's id of an agent: its place among the agents by name, from 1 (the store's ids are ao.agents.id; only their equality matters to Compose).
func agentID(st *state, name string) int64 {
	names := slices.Sorted(maps.Keys(st.roles))
	return int64(slices.Index(names, name) + 1)
}

// PlanInputs reads what store.PlanInputs reads for a would-be run, from the fake's rows: the project's current environment, its workflow, the node's agent and every server.
func (e environments) PlanInputs(ctx context.Context, project, node string) (environment.Inputs, error) {
	var in environment.Inputs
	var err error
	repos(e).state(func(st *state) { in, err = planInputs(st, project, node) })
	return in, err
}

func planInputs(st *state, project, node string) (environment.Inputs, error) {
	in := environment.Inputs{Project: project, Node: node}
	cur, err := currentEnv(st, project)
	if err != nil {
		return in, err
	}
	var found bool
	for _, n := range st.wf[project] {
		in.Workflow = append(in.Workflow, environment.NodeSlots{ID: n.ID, Slots: slices.Clone(n.Slots)})
		if n.ID != node {
			continue
		}
		if err := withAgent(st, &in, n.Agent); err != nil {
			return in, fmt.Errorf("the node %s of %s names the agent %q, which is not there", n.ID, project, n.Agent)
		}
		found, in.Mode = true, n.Mode
	}
	if !found {
		return in, fmt.Errorf("the workflow of %s has no node %q", project, node)
	}
	return in, fillInputs(st, &in, cur)
}

// currentEnv is the project's own current environment.
func currentEnv(st *state, project string) (*environment.Current, error) {
	for _, r := range st.envs {
		if r.cur.Kind == environment.KindProject && r.cur.Project == project {
			c := cloneEnv(r.cur)
			return &c, nil
		}
	}
	return nil, contract.Refuse(404, "The project %s has no environment of its own.", project)
}

// withAgent is the agent of the run: its id, harness, provider and role skills, from its current version.
func withAgent(st *state, in *environment.Inputs, agent string) error {
	role, ok := st.roles[agent]
	if !ok {
		return fmt.Errorf("the agent %q is not there", agent)
	}
	in.Agent, in.Role = agentID(st, agent), slices.Clone(role.Skills)
	in.Harness = strings.TrimSpace(role.Harness + " " + role.HarnessVersion)
	in.Provider.Name = role.Provider
	for _, p := range st.prov.rows {
		if p.Name == role.Provider {
			in.Provider.Hosts = environment.ProviderHosts(p.EgressHosts, p.BaseURL)
		}
	}
	return nil
}

// fillInputs is what every key reads the same way: the environment version, the names of its files' credentials and every server.
func fillInputs(st *state, in *environment.Inputs, cur *environment.Current) error {
	image := cur.Image.Ref
	if cur.Image.Digest != "" {
		img, err := contract.PinnedImage(image, cur.Image.Digest)
		if err != nil {
			return err
		}
		image = img
	}
	in.Env = environment.Environment{Version: int64(cur.Version), Number: cur.Version, Image: image, Extra: cur.Extra, AllowDangerous: cur.Dangerous, Carried: cur.Image.Carried,
		Files: cur.Files, Slots: cur.Slots, Skills: cur.Skills, Egress: slices.Clone(cur.Egress)}
	in.AllSkills = allSkillSources(st)
	in.Names, in.Servers, in.Targets = map[int64]string{}, map[int64]environment.Server{}, planTargets(st, in.Project)
	for _, f := range cur.Files {
		if c, ok := st.creds[f.Secret]; ok {
			in.Names[f.Secret] = c.DisplayName()
		}
	}
	for id, s := range st.servers {
		var owner int64
		if s.OwnerAgent != "" {
			owner = agentID(st, s.OwnerAgent)
		}
		in.Servers[id] = environment.Server{ID: id, Name: s.Name, Kind: s.Transport, AllRuns: s.AllRuns, Owner: owner}
	}
	return nil
}

// CardLessPlanInputs reads what store.PlanInputs reads for the card-less key: the project's current environment (the system project's for ""), the agent's current version, no node,
// every server.
func (e environments) CardLessPlanInputs(ctx context.Context, project, agent, mode string) (environment.Inputs, error) {
	var in environment.Inputs
	var err error
	repos(e).state(func(st *state) { in, err = cardLessInputs(st, project, agent, mode) })
	return in, err
}

func cardLessInputs(st *state, project, agent, mode string) (environment.Inputs, error) {
	if project == "" {
		for _, r := range st.envs {
			if r.cur.Kind == environment.KindProject && r.cur.ProjectKind == environment.SystemProject {
				project = r.cur.Project
			}
		}
	}
	in := environment.Inputs{Project: project, Mode: mode, CardLess: true}
	cur, err := currentEnv(st, project)
	if err != nil {
		return in, err
	}
	if err := withAgent(st, &in, agent); err != nil {
		return in, err
	}
	return in, fillInputs(st, &in, cur)
}

// Recorded is the plan the fake holds for run (PutRecorded).
func (e environments) Recorded(ctx context.Context, run int64) (environment.Recorded, error) {
	var r environment.Recorded
	var ok bool
	repos(e).state(func(st *state) { r, ok = st.runs[run] })
	if !ok {
		return r, contract.Refuse(404, "There is no run R-%d.", run)
	}
	return r, nil
}

// PutImageCheck sets what the image of digest was found to hold (nil: never checked, the fake's default); PutImageNeeds sets what the installed harnesses need in an image.
func (s *Store) PutImageCheck(digest string, c *environment.ImageCheck) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c == nil {
		delete(s.st.imageChecks, digest)
		return
	}
	cp := *c
	cp.Probed, cp.Missing = slices.Clone(c.Probed), slices.Clone(c.Missing)
	s.st.imageChecks[digest] = &cp
}

func (s *Store) PutImageNeeds(needs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.imageNeeds = slices.Clone(needs)
}

func (e environments) ImageCheck(ctx context.Context, digest string) (*environment.ImageCheck, error) {
	var c *environment.ImageCheck
	repos(e).state(func(st *state) {
		if x, ok := st.imageChecks[digest]; ok {
			cp := *x
			cp.Probed, cp.Missing = slices.Clone(x.Probed), slices.Clone(x.Missing)
			c = &cp
		}
	})
	return c, nil
}

// PutFolderIncomplete sets that the project's memory or vault folder is not made (the fake's default is made).
func (s *Store) PutFolderIncomplete(project string, incomplete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.folderIncomplete == nil {
		s.st.folderIncomplete = map[string]bool{}
	}
	s.st.folderIncomplete[project] = incomplete
}

func (e environments) FolderIncomplete(ctx context.Context, project string) (bool, error) {
	var b bool
	repos(e).state(func(st *state) { b = st.folderIncomplete[project] })
	return b, nil
}

// PutImageBuild sets the failed build that bears on the project's image (nil: none, the fake's default).
func (s *Store) PutImageBuild(project string, b *environment.ImageBuild) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.imageBuilds == nil {
		s.st.imageBuilds = map[string]*environment.ImageBuild{}
	}
	if b == nil {
		delete(s.st.imageBuilds, project)
		return
	}
	cp := *b
	s.st.imageBuilds[project] = &cp
}

func (e environments) ImageBuild(ctx context.Context, project string) (*environment.ImageBuild, error) {
	var b *environment.ImageBuild
	repos(e).state(func(st *state) {
		if x, ok := st.imageBuilds[project]; ok {
			cp := *x
			b = &cp
		}
	})
	return b, nil
}

func (e environments) ImageNeeds(ctx context.Context) ([]string, error) {
	var n []string
	repos(e).state(func(st *state) { n = slices.Clone(st.imageNeeds) })
	return n, nil
}

// allSkillSources are the sources whose switch "every run gets all its skills" is on, local first, as store.PlanInputs reads them.
func allSkillSources(st *state) []string {
	var rows []integrations.SkillSource
	for _, r := range st.src.rows {
		if r.s.AllSkills {
			rows = append(rows, r.s)
		}
	}
	rank := func(s integrations.SkillSource) int { // local first
		if s.Kind == integrations.SkillSourceLocal {
			return 0
		}
		return 1
	}
	slices.SortFunc(rows, func(a, b integrations.SkillSource) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Name, b.Name))
	})
	var out []string
	for _, s := range rows {
		out = append(out, s.Name)
	}
	return out
}
