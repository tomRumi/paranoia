package actions

import (
	"context"
	"encoding/json"
	"fmt"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

func workflowActions(s Services) []Action {
	return append(workflowReads(s), widenedSaves(s, workflowSaves(s))...)
}

func workflowReads(s Services) []Action {
	return []Action{
		read("workflows_get", "workflows", "workflows.Workflow", "Read a workflow: its graph and base, the version id a save must be made over (workflows_save, _save_moves and _restore take it as base). A project's workflow slug is found with workflows_of_project.",
			`{"type":"object","properties":{"slug":{"type":"string"}},"required":["slug"]}`,
			func(in struct{ Slug string }) (Target, runFn) {
				return Target{Kind: KindWorkflow, Name: in.Slug}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					w, err := s.Workflows.Workflow(ctx, in.Slug)
					return Done{Summary: fmt.Sprintf("workflow %s, version %d", in.Slug, w.Version), Result: struct {
						Slug    string       `json:"slug"`
						Name    string       `json:"name"`
						Version int          `json:"version"`
						Base    int64        `json:"base"`
						Graph   *graph.Graph `json:"graph"`
					}{w.Slug, w.Name, w.Version, w.VersionID, w.G}}, err
				}
			}),
		read("workflows_of_project", "workflows", "workflows.ProjectWorkflow", "Find the slug of a project's own workflow (the slug workflows_get takes). The system project is refused.",
			`{"type":"object","properties":{"project":{"type":"string"}},"required":["project"]}`,
			func(in struct{ Project string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					slug, err := s.Workflows.ProjectWorkflow(ctx, in.Project)
					return Done{Summary: fmt.Sprintf("the workflow of project %s is %s", in.Project, slug), Result: struct {
						Slug string `json:"slug"`
					}{slug}}, err
				}
			}),
	}
}

func workflowSaves(s Services) []Action {
	const c = "workflows"
	const held = " A change that gives the deputy-owner a new move, takes a gate from the owner, or marks which steps and gates a card may leave out, waits for the owner's Do it."
	return []Action{
		act(c+"_save", c, "workflows.Save", "Save a workflow's graph as its next version. The graph replaces the whole graph: what it leaves out is gone from the new version (read it first with workflows_get and edit that). base is the version id the graph was read at (0 for a new workflow); a save over a newer version is refused."+held,
			`{"type":"object","properties":{"slug":{"type":"string"},"base":{"type":"integer"},"note":{"type":"string"},"graph":{"type":"object","description":"the workflow graph: schema, implicit, nodes, edges, moves"}},"required":["slug","graph"]}`,
			func(in struct {
				Slug  string
				Base  int64
				Note  string
				Graph json.RawMessage
			}) (Target, runFn) {
				return Target{Kind: KindWorkflow, Name: in.Slug}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					g, err := graph.Parse(in.Graph)
					if err != nil {
						return Done{}, contract.Refuse(422, "the graph is not a workflow graph: %v", err)
					}
					v, err := s.Workflows.Save(ctx, by, in.Slug, in.Base, in.Note, g)
					return Done{Summary: fmt.Sprintf("saved workflow %s as version %d", in.Slug, v), Path: "/workflows/" + in.Slug}, err
				}
			}),
		act(c+"_save_moves", c, "workflows.SaveMoves", "Set which move targets a role may use in a workflow (the roles' move table), as its next version. ticked replaces the role's whole list: a target left out is cleared (the current list is in the graph's moves, workflows_get)."+held,
			`{"type":"object","properties":{"slug":{"type":"string"},"base":{"type":"integer"},"role":{"type":"string"},"ticked":{"type":"array","items":{"type":"string"}}},"required":["slug","base","role","ticked"]}`,
			func(in struct {
				Slug   string
				Base   int64
				Role   string
				Ticked []string
			}) (Target, runFn) {
				return Target{Kind: KindWorkflow, Name: in.Slug}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, _, err := s.Workflows.SaveMoves(ctx, by, in.Slug, in.Base, in.Role, in.Ticked)
					return Done{Summary: fmt.Sprintf("saved the moves of %s in workflow %s as version %d", in.Role, in.Slug, v), Path: "/workflows/" + in.Slug}, err
				}
			}),
		act(c+"_restore", c, "workflows.Restore", "Restore an earlier version of a workflow as its next version (n is the version number to copy; the current graph is replaced by it)."+held,
			`{"type":"object","properties":{"slug":{"type":"string"},"base":{"type":"integer"},"n":{"type":"integer"}},"required":["slug","base","n"]}`,
			func(in struct {
				Slug string
				Base int64
				N    int
			}) (Target, runFn) {
				return Target{Kind: KindWorkflow, Name: in.Slug}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, err := s.Workflows.Restore(ctx, by, in.Slug, in.Base, in.N)
					return Done{Summary: fmt.Sprintf("restored version %d of workflow %s as version %d", in.N, in.Slug, v), Path: "/workflows/" + in.Slug}, err
				}
			}),
		act(c+"_update_from_template", c, "workflows.UpdateFromTemplate", "Bring a project's workflow to a newer version of its template (pick names the template version to take); the project's graph is replaced by the template's."+held,
			`{"type":"object","properties":{"project":{"type":"string"},"pick":{"type":"string"},"base":{"type":"integer"},"template_base":{"type":"integer"}},"required":["project","pick","base","template_base"]}`,
			func(in struct {
				Project, Pick string
				Base          int64
				TemplateBase  int64 `json:"template_base"`
			}) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, slug, err := s.Workflows.UpdateFromTemplate(ctx, by, in.Project, in.Pick, in.Base, in.TemplateBase)
					return Done{Summary: fmt.Sprintf("updated workflow %s of project %s from its template: version %d", slug, in.Project, v), Path: "/workflows/" + slug}, err
				}
			}),
		act(c+"_new", c, "workflows.New", "Make a new workflow, as a copy of an existing one (from) or empty.",
			`{"type":"object","properties":{"slug":{"type":"string"},"name":{"type":"string"},"from":{"type":"string"}},"required":["slug","name"]}`,
			func(in struct{ Slug, Name, From string }) (Target, runFn) {
				name := in.Slug
				if in.From != "" {
					name = in.From // a copy is judged as a target on the workflow it copies, as workflows_get is
				}
				return Target{Kind: KindWorkflow, Name: name}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					slug, err := s.Workflows.New(ctx, by, in.Slug, in.Name, in.From)
					return Done{Summary: "made workflow " + slug, Path: "/workflows/" + slug}, err
				}
			}),
	}
}
