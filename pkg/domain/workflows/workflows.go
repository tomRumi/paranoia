// Package workflows is the domain of the workflow designer (design v3 M5): a workflow and its versions, the rules a new workflow's name must meet, the one canonical form a version is stored in,
// the refusal a save answers with, and the repository ports the store and the in-memory fake implement. The graph and its rules are pkg/graph's; none is copied here. It imports the standard
// library, pkg/graph, pkg/contract and the integrations domain (history rows, the unit-of-work guard).
package workflows

import (
	"regexp"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// Workflow is a workflow and its current version. A project's own workflow (Kind project) has its owner and the template version its latest copy or update came from (FromID 0: never copied),
// with that template's current version (a newer one is the badge on the project's workflow page).
type Workflow struct {
	ID, VersionID int64
	Slug, Name    string
	Version       int
	Note          string
	G             *graph.Graph // nil: no saved version yet
	Designer      bool         // the seed wrote this workflow once, and the current version was saved in the designer: the seed leaves it from now on (pkg/seed workflows.go)

	Kind, Owner             string
	FromID, TplCurrentID    int64
	FromSlug                string
	FromVersion, TplCurrent int
}

// Newer is true when the template this project workflow came from has a newer current version than the one copied.
func (x *Workflow) Newer() bool { return x.FromID != 0 && x.TplCurrentID != x.FromID }

// Agent is an agent a graph may name: its name and its move role ("" = none).
type Agent struct{ Name, MoveRole string }

// TemplateRow is one line of the template list.
type TemplateRow struct {
	Slug, Name, Updated, By string
	Used                    []string // the projects whose own workflow was copied from it
	Version                 int
	G                       *graph.Graph // nil: it does not parse or has no version
}

// ProjectRow is one project's own workflow in the list.
type ProjectRow struct {
	Project, Slug, Updated, By string
	From                       string // the template it was last copied from; "" for none
	Version, FromVersion       int
	G                          *graph.Graph // nil: it does not parse or has no version
}

// VersionRow is one saved version of a workflow.
type VersionRow struct {
	ID            int64
	Version       int
	Note, Who, At string
	SHA           string
	Current       bool
	Pinned        int // cards that run on this version now
	G             *graph.Graph
}

// Offer is what a project's connector says it offers (its manifest), or why it could not be asked (Err).
type Offer struct {
	Verbs         []string
	PublishIsNoop bool
	Err           string
}

// Refusal is a save the rules refuse: its words, and the findings, placed. Stale: the save was made on a version that is no longer current.
type Refusal struct {
	Text     string
	Findings []graph.Finding
	Stale    bool
}

func (r Refusal) Error() string { return r.Text }

var (
	slugRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,40}$`)
	notSlug = regexp.MustCompile(`[^a-z0-9]+`)
)

// ProjectPrefix starts the slugs of the projects' own workflows (store.ProjectWorkflowSlug).
const ProjectPrefix = "project-"

// NewName makes the slug and the name of a new template: the slug as given or made from the name, the name as given or the slug. A slug that is not 2 to 41 of lower-case letters, digits and
// dashes is refused, and so is one that starts with project-.
func NewName(slug, name string) (string, string, error) {
	slug, name = strings.TrimSpace(slug), strings.TrimSpace(name)
	if slug == "" {
		slug = strings.Trim(notSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	}
	if name == "" {
		name = slug
	}
	if !slugRe.MatchString(slug) {
		return "", "", Refusal{Text: "The new workflow needs a short name: lower-case letters, digits and dashes, 2 to 41 of them."}
	}
	if strings.HasPrefix(slug, ProjectPrefix) {
		return "", "", Refusal{Text: "A template's short name cannot start with project-: those are the projects' own workflows."}
	}
	return slug, name, nil
}

// EmptyGraph is a new workflow's first version when it starts from nothing: a trigger and Done, which passes every rule; the owner draws the rest on the canvas.
const EmptyGraph = `{"schema": 1,
 "implicit": {"backlog": {"key": "backlog", "name": "Backlog", "owners": ["owner"]}, "blocked": {"key": "blocked", "name": "Blocked"}},
 "nodes": [
  {"id": "n1", "type": "trigger", "x": 30, "y": 20, "cfg": {"name": "Card placed", "kind": "owner_places"}},
  {"id": "n2", "type": "stage", "x": 250, "y": 20, "cfg": {"key": "done", "name": "Done", "icon": "done", "kind": "done"}}
 ],
 "edges": [{"from": "n1", "to": "n2", "kind": "next"}],
 "moves": {"owner": [["done", "backlog"]]}}`

// Canonical is the one form a version is stored in: the parsed graph written back out (pkg/graph MarshalIndent), and that form parsed again, whose hash is the version's.
func Canonical(g *graph.Graph) ([]byte, *graph.Graph, error) {
	b, err := g.MarshalIndent()
	if err != nil {
		return nil, nil, err
	}
	g2, err := graph.Parse(b)
	return b, g2, err
}

// ErrNoWorkflow is a workflow slug that names none; ErrNoProject a project that has no workflow of its own (or none at all).
var (
	ErrNoWorkflow = contract.Refuse(404, "There is no such workflow.")
	ErrNoProject  = contract.Refuse(404, "There is no workflow for that project.")
)
