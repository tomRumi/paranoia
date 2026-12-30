package workflows

// What the designer's pages read: the template list, a workflow and its header, the canvas's names, the versions, and the Update from template screen. Reads only; each is on the
// repositories outside a unit.

import (
	"context"
	"sort"
	"strings"

	"agent_orchestrator/pkg/domain/environment"
	wf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
)

// Templates lists the templates by slug, each with its current version and the projects whose own workflow was copied from it.
func (s *Service) Templates(ctx context.Context) ([]wf.TemplateRow, error) {
	return s.UoW.Read().Workflows().Templates(ctx)
}

// Projects lists the projects' own workflows by project, each with its current version.
func (s *Service) Projects(ctx context.Context) ([]wf.ProjectRow, error) {
	return s.UoW.Read().Workflows().Projects(ctx)
}

// Workflow is the workflow of that slug and its current version (wf.ErrNoWorkflow: none).
func (s *Service) Workflow(ctx context.Context, slug string) (wf.Workflow, error) {
	return s.UoW.Read().Workflows().Current(ctx, slug, false)
}

// VersionGraph is the graph of version n of the workflow (nil: there is none): what Restore would save.
func (s *Service) VersionGraph(ctx context.Context, slug string, n int) (*graph.Graph, error) {
	r := s.UoW.Read().Workflows()
	x, err := r.Current(ctx, slug, false)
	if err != nil {
		return nil, err
	}
	return r.VersionGraph(ctx, x.ID, n)
}

// Header is what every workflow page shares besides the workflow: the projects that run it and the number of its versions.
func (s *Service) Header(ctx context.Context, x *wf.Workflow) (used []string, versions int) {
	r := s.UoW.Read()
	used, _ = r.Binding().Bound(ctx, x.ID)
	vs, _ := r.Workflows().Versions(ctx, x.ID)
	return used, len(vs)
}

// Versions lists a workflow's versions, newest first.
func (s *Service) Versions(ctx context.Context, x *wf.Workflow) ([]wf.VersionRow, error) {
	return s.UoW.Read().Workflows().Versions(ctx, x.ID)
}

// ProjectWorkflow is the slug of the project's own workflow (wf.ErrNoProject: it has none).
func (s *Service) ProjectWorkflow(ctx context.Context, project string) (string, error) {
	slug, ok, err := s.UoW.Read().Workflows().OfProject(ctx, project)
	if err != nil || !ok {
		return "", errOr(err, wf.ErrNoProject)
	}
	return slug, nil
}

// MetaFor collects the names the canvas offers: agents, move roles, server slots (those the graphs and the projects already use; a new name may be typed), and the findings of g's own rules.
func (s *Service) MetaFor(ctx context.Context, g *graph.Graph) Meta {
	r := s.UoW.Read()
	cat, names, _ := catalog(ctx, r)
	roles, servers := map[string]bool{"owner": true}, map[string]bool{}
	for _, n := range strings.Fields(environment.FixedTools) {
		servers[n] = true
	}
	as, _ := r.Workflows().Agents(ctx)
	for _, a := range as {
		if a.MoveRole != "" {
			roles[a.MoveRole] = true
		}
	}
	slots, _ := r.Workflows().Slots(ctx)
	for _, n := range slots {
		servers[n] = true
	}
	for _, n := range g.Nodes {
		for _, m := range n.Cfg.MCP {
			servers[m] = true
		}
	}
	for _, x := range g.Roles() {
		roles[x] = true
	}
	return Meta{Agents: names, Roles: sorted(roles), Servers: sorted(servers), Findings: graph.Check(g, cat)}
}

func sorted(m map[string]bool) []string {
	var o []string
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}

// Update is the confirm screen of Update from template: the project's workflow, the templates to pick from, the template picked (default: the one the workflow came from, else the first), and
// the graphs to compare: the template's, and the version the project's workflow was copied from (nil when it has none).
type Update struct {
	Slug      string // the project's workflow
	W         wf.Workflow
	Templates []wf.TemplateRow
	Pick      string
	T         *wf.Workflow // nil: the pick is no template
	Copied    *graph.Graph // what the project's workflow was when it was copied
}

// UpdateView reads the confirm screen of the project; pick is the template asked for ("": the default).
func (s *Service) UpdateView(ctx context.Context, project, pick string) (Update, error) {
	r := s.UoW.Read().Workflows()
	var u Update
	slug, ok, err := r.OfProject(ctx, project)
	if err != nil || !ok {
		return u, errOr(err, wf.ErrNoProject)
	}
	if u.W, err = r.Current(ctx, slug, false); err != nil {
		return u, err
	}
	u.Slug = slug
	if pick == "" {
		pick = u.W.FromSlug
	}
	if u.Templates, err = r.Templates(ctx); err != nil {
		return u, err
	}
	if pick == "" && len(u.Templates) > 0 {
		pick = u.Templates[0].Slug
	}
	u.Pick = pick
	if t, err := r.Current(ctx, pick, false); err == nil && t.Kind == "template" {
		u.T = &t
		if u.W.FromID != 0 {
			u.Copied, _ = r.GraphByID(ctx, u.W.FromID)
		}
	}
	return u, nil
}
