// Package environment is the service behind the Environment form (design v3 M4 §4): one page per environment that shows everything a run of it gets (image, network, tool
// servers, skills, credentials, the harness of each agent, limits) and saves the parts the environment owns as one new version. Each part it does not own (a tool server, a
// skill source, a credential, an agent) is picked from the service that owns it, never typed. It imports only the domain, pkg/contract and the integrations services.
package environment

import (
	"context"
	"encoding/json"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// Service is the Environment form's service.
type Service struct {
	UoW          integrations.UnitOfWork
	Credentials  *svc.Credentials  // the secret-file picker (Choices, Allowed)
	ToolServers  *svc.ToolServers  // the slot and tick pickers (Picker, Pickable)
	SkillSources *svc.SkillSources // the skill picker (List, Resolve); nil: no skill can be picked, said in words
	// Pin finds an image on this box: its digest and labels (pkg/envimage, wired by cmd/ao). nil: this instance cannot pin, and a pin is refused in words.
	Pin func(ctx context.Context, ref string) (environment.Pin, error)
	// Evidence is the sentence of the project's evidence gap ("" when none: its workflow has no tester, or its evidence kind can judge a pass), from pkg/wfbind, the check the turn-on uses (cmd/ao). nil: this instance does not check.
	Evidence func(ctx context.Context, project string) (string, error)
	// Goals is the sentence of the project having no goals written ("" when it has some), from pkg/wfbind (cmd/ao). nil: this instance does not check.
	Goals func(ctx context.Context, project string) (string, error)
	// Deputy is the sentence of the deputy-owner having no real provider while the other agents have one ("" when there is none), from pkg/wfbind (cmd/ao). The Done check is the deputy-owner's, for every project. nil: this instance does not check.
	Deputy func(ctx context.Context) (string, error)
	// MemoryLacks are the memory tokens the agents of the project's workflow lack (pkg/provision ProjectLacks, cmd/ao). nil: this instance does not check.
	MemoryLacks func(ctx context.Context, project string) ([]Fix, error)
}

// Ref names an environment: a project's own (Project), or one by its name (Name: the template, the system project's).
// System: the system project's own, found by its kind (the environment every run with no card runs in); it wins over Project and Name.
type Ref struct {
	Project, Name string
	System        bool
}

// NoneChoice is the slot answer "None: this project has none" as the form sends it: not a server name (those have no parentheses).
const NoneChoice = "(none)"

// neverSetting is the never list's setting (pkg/ready NeverHosts reads the same row for every run start).
const neverSetting = "egress_never_hosts"

// Find is the current version of the environment ref names.
func (s *Service) Find(ctx context.Context, ref Ref) (environment.Current, error) {
	r := s.UoW.Read().Environments()
	name := ref.Name
	if ref.System {
		n, err := r.OfSystem(ctx)
		if err != nil {
			return environment.Current{}, err
		}
		name = n
	} else if ref.Project != "" {
		n, err := r.OfProject(ctx, ref.Project)
		if err != nil {
			return environment.Current{}, err
		}
		name = n
	}
	return r.Get(ctx, name)
}

// ContainerHref, WebsitesHref, SecretsHref and ImageHref are the project's tabs that hold the parts of its environment (the Image page is the Container tab's builder).
func ContainerHref(project string) string { return "/projects/" + project + "/container" }
func WebsitesHref(project string) string  { return "/projects/" + project + "/websites" }
func SecretsHref(project string) string   { return "/projects/" + project + "/secrets" }
func ImageHref(project string) string     { return "/projects/" + project + "/environment/image" }

// DefaultsHref is the page of an environment that is no project's: the template (name "") on Resources → Defaults for new projects, the system project's by its name.
func DefaultsHref(name string) string {
	if name == "" || name == environment.KindTemplate {
		return "/integrations/defaults"
	}
	return "/integrations/defaults/" + name
}

// Home is the one page that edits an environment: a project's own on its Container tab (Websites and Secrets hold the other parts), the template and the system project's on Defaults.
func Home(c environment.Current) string {
	if c.Kind == environment.KindProject && c.Project != "" && c.ProjectKind != environment.SystemProject {
		return ContainerHref(c.Project)
	}
	return DefaultsHref(c.Name)
}

// UsedBy says in one line whose environment this is.
func UsedBy(c environment.Current) string {
	switch {
	case c.Kind == environment.KindTemplate:
		return "The template: a new project starts with a copy of its current version, and owns the copy from then on. Changing the template changes no existing project."
	case c.ProjectKind == environment.SystemProject:
		return "The environment of Paranoia itself: chats and the deputy run here."
	}
	return "The environment of the project " + c.Project + ": every run of its cards uses it."
}

// OwnsWorkflow says whether the environment belongs to a project whose workflow asks it for slots (the template and the system project's have no card workflow).
func OwnsWorkflow(c environment.Current) bool {
	return c.Kind == environment.KindProject && c.Project != "" && c.ProjectKind != environment.SystemProject
}

// never is the never list, read as a run start reads it: a missing or unreadable row is an error in words, never an empty list.
func (s *Service) never(ctx context.Context) ([]string, error) {
	raw, ok, err := s.UoW.Read().Settings().Lookup(ctx, neverSetting)
	if err != nil {
		return nil, err
	}
	var never []string
	if !ok || json.Unmarshal(raw, &never) != nil {
		return nil, contract.Refuse(503, "The never list (setting %s) cannot be read, so no egress host can be checked. Nothing was saved.", neverSetting)
	}
	return never, nil
}

// Missing is, for an environment Find does not find, whether its page should be there and the words with the next step: a project that exists (it is made with its
// environment, migration 0705, so the database lost it) or the template (`ao seed` makes it). ok is false for anything else: no such page.
func (s *Service) Missing(ctx context.Context, ref Ref) (words string, ok bool) {
	switch {
	case ref.Project != "":
		if _, err := s.UoW.Read().Projects().Scope(ctx, ref.Project); err != nil {
			return "", false
		}
		return "The project " + ref.Project + " has no environment of its own. A project is made with its environment, so the database lost it: restore the last backup, or ask the operator to give the project a copy of the template environment.", true
	case ref.Name == environment.KindTemplate:
		return "There is no template environment, which every new project copies. Run `ao seed` (it makes the template), or restore the last backup.", true
	}
	return "", false
}
