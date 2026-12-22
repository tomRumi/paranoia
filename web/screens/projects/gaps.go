package projects

import (
	"context"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/wfbind"
)

// gapsFor is everything that stops the project's workflow from running, once: the binding's findings and the plan page's (envsvc ProjectFixes), the one list the overview and the Projects
// list both read. What cannot be read is a gap, never an empty list.
func (s *S) gapsFor(ctx context.Context, slug string) []wfbind.Gap {
	findings, err := wfbind.Status(ctx, s.DB, slug, wfbind.AskInstalled(ctx, s.DB, s.Catalog, slug))
	if err != nil {
		findings = []graph.Finding{{Text: "the workflow could not be checked against the project"}}
	}
	out := wfbind.GapsOf(slug, findings)
	home := "/projects/" + slug
	if s.Env == nil {
		return append(out, wfbind.Gap{Text: "What each run would get cannot be worked out on this instance.", Href: home + "/environment/plan"})
	}
	fixes, err := s.Env.ProjectFixes(ctx, slug)
	if err != nil {
		return append(out, wfbind.Gap{Text: "What each run would get could not be worked out now. Open what each run gets to see why.", Href: home + "/environment/plan"})
	}
	known := map[string]bool{} // the binding already says it, with the same link
	for _, g := range out {
		known[g.Href] = true
	}
	for _, f := range fixes {
		if !known[f.Href] {
			out = append(out, wfbind.Gap{Text: f.Text, Href: f.Href})
		}
	}
	return out
}

// kind is a choice of the New project form: what the project is for.
type kind struct{ Key, What string }

// kinds are what a project may be for. The kind names the project's place in the vault's list of expected keys and says what its cards are; the template (its workflow and agents) is chosen apart.
var kinds = []kind{
	{"software", "software: cards change code in a repository and tests prove the change"},
	{"website", "website: cards change a site, and a visitor's view proves the change"},
	{"operations", "operations: cards are recurring jobs on a system, such as checks and upkeep"},
	{"other", "other: anything else"},
}

// starter is a workflow template as New project shows it: its agents and the steps they run.
type starter struct {
	Slug   string
	Agents []wfbind.AgentSteps
}

func (s *S) templates(r *http.Request) []starter {
	var out []starter
	for _, slug := range s.workflows(r) {
		a, _ := wfbind.OfWorkflow(r.Context(), s.DB, slug)
		out = append(out, starter{Slug: slug, Agents: a})
	}
	return out
}

// action is the one primary action of the project's page: what the owner does next.
type action struct{ Href, Label string }

// primaryOf is that action: while something is missing, the page that fixes the first thing (the Container tab for what it holds, the settings for the connector), else the board.
func primaryOf(slug string, gaps []wfbind.Gap) action {
	if len(gaps) == 0 {
		return action{"/board/" + slug, "Open the board"}
	}
	if strings.HasPrefix(gaps[0].Href, "/projects/"+slug+"/container") {
		return action{gaps[0].Href, "Set up the container"}
	}
	return action{gaps[0].Href, "Fix what is missing"}
}
