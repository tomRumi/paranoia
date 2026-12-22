package actions

import (
	"context"
	"fmt"

	"agent_orchestrator/pkg/contract"
)

// setupActions are what the owner does in the New project dialog and on the project's code-host page: make the project from a workflow template and give it its repository. What follows
// is the owner's other pages, and the deputy-owner's other classes: the project's goals and connector (projects_save_settings), its environment (environments_save), its agents' project
// instructions (agents_save_project), its workflow (workflows_*). They are not repeated here.
func setupActions(s Services) []Action {
	const c = "setup"
	const hostIn = `"host":{"type":"string","description":"the code host's name, from setup_code_hosts"}`
	return []Action{
		read(c+"_templates", c, "provision.Templates", "List the workflow templates New project offers (the slugs setup_create_project takes as workflow).", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "workflow templates"}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					t, err := s.Provision.Templates(ctx)
					return Done{Summary: fmt.Sprintf("%d workflow templates", len(t)), Result: t}, err
				}
			}),
		act(c+"_create_project", c, "provision.Create", "Create a project as New project does: its slug, a card prefix, a workflow template (setup_templates) and its kind (software, website, operations or other). The project gets its own copy of the template environment and workflow, its memory and its place in the vault. It starts inactive when it cannot run its workflow yet; its project page says what is missing. Then set it up with projects_save_settings (goals, connector), environments_save, agents_save_project and workflows_* (each its own switch), and give it a repository with setup_pick_repo or setup_create_repo. Refused for the system project.",
			`{"type":"object","properties":{"slug":{"type":"string","description":"lower case letters, digits and single hyphens"},"prefix":{"type":"string","description":"2 to 6 capitals or digits, starting with a letter"},"workflow":{"type":"string"},"kind":{"type":"string","enum":["software","website","operations","other"]}},"required":["slug","prefix","workflow","kind"]}`,
			func(in struct{ Slug, Prefix, Workflow, Kind string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Slug}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					failed, err := s.Provision.Create(ctx, NewProject{in.Slug, in.Prefix, in.Workflow, in.Kind}, int64(by))
					words := "created project " + in.Slug
					if len(failed) > 0 {
						words += fmt.Sprintf("; steps to retry on its page: %v", failed)
					}
					return Done{Summary: words, Path: "/projects/" + in.Slug}, err
				}
			}),
		read(c+"_code_hosts", c, "codehosts.List", "List the code hosts registered under Integrations (name, kind of module, address, bot, whether it has a token, and the projects on it). A token is never shown.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindCodeHost, Name: "all"}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					hs, err := s.CodeHosts.List(ctx)
					type host struct {
						Name, Module, WebURL, Bot string
						HasToken                  bool
						Projects                  []string
					}
					out := []host{}
					for _, h := range hs {
						x := host{Name: h.Name, Module: h.Module, WebURL: h.WebURL, Bot: h.Bot, HasToken: h.Token != nil}
						for _, u := range h.Projects {
							x.Projects = append(x.Projects, u.Name)
						}
						out = append(out, x)
					}
					return Done{Summary: fmt.Sprintf("%d code hosts", len(out)), Result: out}, err
				}
			}),
		read(c+"_repos", c, "codehosts.Repos", "List the repositories the code host's bot can reach, for setup_pick_repo.", `{"type":"object","properties":{`+hostIn+`},"required":["host"]}`,
			func(in struct{ Host string }) (Target, runFn) {
				return Target{Kind: KindCodeHost, Name: in.Host}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					a, err := s.CodeHosts.Repos(ctx, in.Host)
					return Done{Summary: fmt.Sprintf("%d repositories on %s", len(a.Repos), in.Host), Result: a}, err
				}
			}),
		act(c+"_pick_repo", c, "codehosts.PickForProject", "Put a project on a code host and an existing repository (owner/name as setup_repos lists it), with its base branch (empty: the repository's). The project's connector becomes the host's; the connector's health and the repository's webhook are checked and said in words. The system project is refused.",
			`{"type":"object","properties":{"project":{"type":"string"},`+hostIn+`,"repo":{"type":"string"},"base":{"type":"string"}},"required":["project","host","repo"]}`,
			func(in struct{ Project, Host, Repo, Base string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					p, err := s.CodeHosts.PickForProject(ctx, int64(by), in.Project, in.Host, in.Repo, in.Base)
					return Done{Summary: fmt.Sprintf("project %s is on %s, repository %s. %s", in.Project, in.Host, p.Repo, p.Health), Path: "/projects/" + in.Project + "/settings"}, err
				}
			}),
		act(c+"_create_repo", c, "codehosts.CreateRepoForProject", "Have the code host's bot create a new repository for a project and pick it (name empty: the project's slug). Only for a host whose module can create repositories. The system project is refused.",
			`{"type":"object","properties":{"project":{"type":"string"},`+hostIn+`,"name":{"type":"string"}},"required":["project","host"]}`,
			func(in struct{ Project, Host, Name string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					p, err := s.CodeHosts.CreateRepoForProject(ctx, int64(by), in.Project, in.Host, in.Name)
					return Done{Summary: fmt.Sprintf("created repository %s on %s for project %s. %s", p.Repo, in.Host, in.Project, p.Health), Path: "/projects/" + in.Project + "/settings"}, err
				}
			}),
	}
}
