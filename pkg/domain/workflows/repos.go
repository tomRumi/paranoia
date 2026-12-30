package workflows

import (
	"context"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/graph"
)

// UnitOfWork is the integrations one for this domain's repositories: Do runs fn in one transaction (never nested: integrations.BeginUnit), Read is the repositories outside any
// transaction, whose writes fail with integrations.ErrReadOnly.
type UnitOfWork interface {
	Do(ctx context.Context, fn func(ctx context.Context, r Repos) error) error
	Read() Repos
}

// Repos are the repositories of one unit of work.
type Repos interface {
	History() integrations.HistoryRepo
	Workflows() WorkflowRepo
	Binding() BindRepo
}

// Asker asks the connector of each project that names one what it offers (design 4.2, 4.6: asked, never guessed). The service runs it BEFORE any row lock is taken: the call goes to the
// broker and may take its time. A project that names no connector is not in the answer.
type Asker interface {
	Ask(ctx context.Context, slugs []string) map[string]Offer
}

// BindRepo is the rule of the projects that run a workflow, read from their rows (pkg/wfbind).
type BindRepo interface {
	// Bound lists the slugs of the projects that run the workflow.
	Bound(ctx context.Context, wid int64) ([]string, error)
	// Check runs Bind and the board rule for every project bound to the workflow wid, with the connectors' answers (asked), and returns the findings and the slugs it checked. A project
	// whose connector was not asked is a finding.
	Check(ctx context.Context, g *graph.Graph, wid int64, asked map[string]Offer) ([]graph.Finding, []string, error)
}

// WorkflowRepo is ao.workflows and ao.workflow_versions with what a graph is checked against. It records no history: the service does, in the same unit.
type WorkflowRepo interface {
	// Current is the workflow of that slug and its current version; with lock it holds the workflow row until the unit ends. A missing workflow is a 404 refusal.
	Current(ctx context.Context, slug string, lock bool) (Workflow, error)
	// Create adds a template; ok is false when the slug is taken.
	Create(ctx context.Context, slug, name string) (id int64, ok bool, err error)
	// AddVersion writes the canonical graph as the workflow's next version (never an UPDATE: a trigger forbids it), makes it current and returns it. template: the template version it is
	// copied from, 0 for none.
	AddVersion(ctx context.Context, wid int64, canonical []byte, sha, note string, by, template int64) (vid int64, version int, err error)
	// Templates lists the templates by slug, with their current version.
	Templates(ctx context.Context) ([]TemplateRow, error)
	// Projects lists the own workflows of the listed projects (not the system project, not archived), by project.
	Projects(ctx context.Context) ([]ProjectRow, error)
	// Versions lists a workflow's versions, newest first; Current is set on the one it holds as current.
	Versions(ctx context.Context, wid int64) ([]VersionRow, error)
	// VersionGraph is the graph of version n of the workflow (nil: there is none).
	VersionGraph(ctx context.Context, wid int64, n int) (*graph.Graph, error)
	// GraphByID is the graph of one version (nil: there is none); VersionNo its number (0: none).
	GraphByID(ctx context.Context, id int64) (*graph.Graph, error)
	VersionNo(ctx context.Context, id int64) (int, error)
	// OfProject is the slug of the project's own workflow; ok is false when the project has none.
	OfProject(ctx context.Context, project string) (slug string, ok bool, err error)
	// Agents are the unarchived agents; Slots the server slot names the projects use.
	Agents(ctx context.Context) ([]Agent, error)
	Slots(ctx context.Context) ([]string, error)
}
