package actions

import (
	"context"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

const (
	schemaName = `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`
	classInt   = "integrations"
)

type nameIn struct{ Name string }

func integrationActions(s Services) []Action {
	return append(append(providerActions(s), append(toolServerActions(s), append(skillSourceActions(s), skillActions(s)...)...)...), memoryActions(s)...)
}

// memoryActions attach the memory service harness-memory (hms), a product of its own that Paranoia works without (owner, 2026-12-17): the deputy-owner suggests it and connects it
// once the owner allows integrations. The same request as the Memory page's Connect; the box does the install and the deploy, and refuses when memory is connected already.
func memoryActions(s Services) []Action {
	return []Action{
		act("memory_connect", classInt, "deploy.RequestMemory", "Connect the memory service harness-memory (hms) to this install, as the Memory page's Connect does: the box installs it from the running release and deploys that release again with memory on (agents then get project, agent and shared memory). Read the outcome with updates_deploy_status.",
			`{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindDeploy, Name: "memory"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Deploy.RequestMemory(ctx, int64(by), DeputyAgent)
					return Done{Summary: "asked the box to connect the memory service (harness-memory); it installs it from the running release and restarts the app", Path: "/memory"}, err
				}
			}),
	}
}

// providerActions never carry a key: Add passes none (a provider that signs in with one is refused by the service: "Paste the key"), and SetKey is not an action at all.
func providerActions(s Services) []Action {
	const c = classInt
	prov := func(name string) Target { return Target{Kind: KindProvider, Name: name} }
	return []Action{
		act("providers_add", c, "providers.Add", "Add a model provider from an installed module. It takes no key: a provider that needs one is refused, and the owner pastes the key on its page.",
			`{"type":"object","properties":{"module":{"type":"string"},"auth":{"type":"string"},"name":{"type":"string"}},"required":["module"]}`,
			func(in struct{ Module, Auth, Name string }) (Target, runFn) {
				n := in.Name
				if n == "" {
					n = in.Module // the module's default name
				}
				return prov(n), func(ctx context.Context, by contract.ActorID) (Done, error) {
					a, err := s.Providers.Add(ctx, int64(by), in.Module, integrations.AuthKind(in.Auth), in.Name, "")
					return Done{Summary: "added model provider " + a.Provider.Name, Result: a.Check, Path: "/integrations/providers/" + a.Provider.Name}, err
				}
			}),
		act("providers_check", c, "providers.Check", "Check a model provider with its module.", schemaName,
			func(in nameIn) (Target, runFn) {
				return prov(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					ck, err := s.Providers.Check(ctx, int64(by), in.Name)
					return Done{Summary: "checked model provider " + in.Name, Result: ck, Path: "/integrations/providers/" + in.Name}, err
				}
			}),
		act("providers_set_enabled", c, "providers.SetEnabled", "Turn a model provider on or off.",
			`{"type":"object","properties":{"name":{"type":"string"},"on":{"type":"boolean"}},"required":["name","on"]}`,
			func(in struct {
				Name string
				On   bool
			}) (Target, runFn) {
				return prov(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Providers.SetEnabled(ctx, int64(by), in.Name, in.On)
					return Done{Summary: fmt.Sprintf("set model provider %s enabled=%v", in.Name, in.On), Path: "/integrations/providers/" + in.Name}, err
				}
			}),
		act("providers_remove", c, "providers.Remove", "Remove a model provider. Refused while an agent is on it (the owner moves them to another model in the Remove dialog) or a run is going on it.", schemaName,
			func(in nameIn) (Target, runFn) {
				return prov(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Providers.Remove(ctx, int64(by), in.Name)
					return Done{Summary: "removed model provider " + in.Name, Path: "/integrations"}, err
				}
			}),
		act("providers_add_models", c, "providers.AddModels", "Add models to a provider.",
			`{"type":"object","properties":{"name":{"type":"string"},"models":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"context_tokens":{"type":"integer"},"max_output_tokens":{"type":"integer"},"vision":{"type":"boolean"}},"required":["id"]}}},"required":["name","models"]}`,
			func(in struct {
				Name   string
				Models []integrations.ModelSpec
			}) (Target, runFn) {
				return prov(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Providers.AddModels(ctx, int64(by), in.Name, in.Models)
					return Done{Summary: fmt.Sprintf("added %d model(s) to provider %s", len(in.Models), in.Name), Path: "/integrations/providers/" + in.Name + "/models"}, err
				}
			}),
		act("providers_change_model", c, "providers.ChangeModel", "Change one model of a provider: action is add, edit, refresh, enable, disable or remove.",
			`{"type":"object","properties":{"name":{"type":"string"},"change":{"type":"object","properties":{"Action":{"type":"string","enum":["add","edit","refresh","enable","disable","remove"]},"Model":{"type":"string"},"ContextTokens":{"type":"integer"},"MaxOutputTokens":{"type":"integer"},"Vision":{"type":"boolean"}},"required":["Action","Model"]}},"required":["name","change"]}`,
			func(in struct {
				Name   string
				Change svc.ModelChange
			}) (Target, runFn) {
				return prov(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Providers.ChangeModel(ctx, int64(by), in.Name, in.Change)
					return Done{Summary: fmt.Sprintf("%s model %s of provider %s", in.Change.Action, in.Change.Model, in.Name), Path: "/integrations/providers/" + in.Name + "/models"}, err
				}
			}),
	}
}

func toolServerActions(s Services) []Action {
	const c = classInt
	server := func(name string) Target { return Target{Kind: KindToolServer, Name: name} }
	return []Action{
		read("tool_servers_get", c, "toolservers.Get", "Read one tool server in the shape tool_servers_save takes (its sign-in names a credential; no secret value is shown).", schemaName,
			func(in nameIn) (Target, runFn) {
				return server(in.Name), func(ctx context.Context, _ contract.ActorID) (Done, error) {
					x, err := s.ToolServers.Get(ctx, in.Name)
					return Done{Summary: "tool server " + in.Name, Result: x}, err
				}
			}),
		read("tool_servers_list", c, "toolservers.List", "List every tool server.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return server("(all)"), func(ctx context.Context, _ contract.ActorID) (Done, error) {
					l, err := s.ToolServers.List(ctx)
					return Done{Summary: fmt.Sprintf("%d tool server(s)", len(l)), Result: l}, err
				}
			}),
		act("tool_servers_save", c, "toolservers.Save", "Add (new: true) or edit a tool server. The server replaces the whole row: what it leaves out is cleared (read it first with tool_servers_get). Its sign-in names a credential the owner declared; it never holds a secret value. A server the deputy-owner's own runs get (in the system environment's Extra or slots, every run's, an agent's own), a seeded one and one scoped to the system project are refused. Commands (an SSH server's list of allowed commands) is the owner's alone: hand back what tool_servers_get gave or leave it out; a listed server keeps its address and credential and is not removed.",
			`{"type":"object","properties":{"server":{"type":"object","description":"field names as written here: Name, Transport (http|stdio), URL, Command, Scope, Auth {Kind, Cred, User, Path}, Tools, Classes, AllRuns, Keeps, Note, Commands"},"new":{"type":"boolean"}},"required":["server"]}`,
			func(in struct {
				Server integrations.ToolServer
				New    bool
			}) (Target, runFn) {
				t := server(in.Server.Name)
				t.Project = in.Server.Scope.Project
				t.Owned = inputReachesDeputy(in.Server)
				return t, func(ctx context.Context, by contract.ActorID) (Done, error) {
					if err := holdListOnSave(ctx, s.ToolServers, in.Server); err != nil {
						return Done{}, err
					}
					err := s.ToolServers.Save(ctx, int64(by), in.Server, in.New)
					return Done{Summary: "saved tool server " + in.Server.Name, Path: svc.ToolServerHref(in.Server.Name)}, err
				}
			}),
		act("tool_servers_remove", c, "toolservers.Remove", "Remove a tool server: each environment that lists it gets a next version without it. Refused while a project slot names it (the owner picks another server in the Remove dialog) or a run is using it.", schemaName,
			func(in nameIn) (Target, runFn) {
				return server(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					if err := holdListOnRemove(ctx, s.ToolServers, in.Name); err != nil {
						return Done{}, err
					}
					err := s.ToolServers.Remove(ctx, int64(by), in.Name)
					return Done{Summary: "removed tool server " + in.Name, Path: "/integrations/tools"}, err
				}
			}),
		act("tool_servers_check", c, "toolservers.Check", "Check a tool server: the broker lists its tools.", schemaName,
			func(in nameIn) (Target, runFn) {
				return server(in.Name), func(ctx context.Context, _ contract.ActorID) (Done, error) {
					ck, err := s.ToolServers.Check(ctx, in.Name)
					return Done{Summary: "checked tool server " + in.Name, Result: ck, Path: svc.ToolServerHref(in.Name)}, err
				}
			}),
	}
}

// skillActions read the skills of every source and save one of the local source. A read aims at the skills as a whole; a save aims at the one it names, which the policy judges.
func skillActions(s Services) []Action {
	const c = classInt
	all := Target{Kind: KindSetting, Name: "skills"}
	return []Action{
		read("skills_list", c, "skillsources.List", "List the skill sources and every skill in them with its description. A skill is named as an agent's or a project's list holds it: <skill> for local, <source>/<skill> for another source.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return all, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					ls, err := s.SkillSources.List(ctx)
					if err != nil {
						return Done{}, err
					}
					var out []listedSource
					for _, l := range ls {
						src := listedSource{Source: l.Source.Name, EveryRunGetsAll: l.Source.AllSkills, Unread: l.Words}
						for _, k := range l.Skills {
							src.Skills = append(src.Skills, listedSkill{k.Qualified(), k.Description})
						}
						out = append(out, src)
					}
					return Done{Summary: fmt.Sprintf("%d skill source(s)", len(out)), Result: out, Path: "/integrations/skills"}, nil
				}
			}),
		read("skills_get", c, "skillsources.Skill", "Read one skill's SKILL.md; name it as skills_list does.", schemaName,
			func(in nameIn) (Target, runFn) {
				return all, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					source, name, named := strings.Cut(in.Name, "/")
					if !named {
						source, name = integrations.LocalSource, in.Name
					}
					k, text, err := s.SkillSources.Skill(ctx, source, name)
					return Done{Summary: "skill " + in.Name, Result: map[string]string{"name": k.Qualified(), "description": k.Description, "SKILL.md": text}}, err
				}
			}),
		act("skills_save", c, "skills.Save", "Write a skill of the local source: a new one (name in lower-case letters, digits and hyphens) or a new version of one that is there, which it replaces (read it with skills_get first). text is the whole SKILL.md, with a description line in its front matter (a new skill without one is refused). A skill the deputy-owner is given itself is refused. Saving a skill gives it to no agent: add it to the agent's or the project's skills.",
			`{"type":"object","properties":{"name":{"type":"string"},"text":{"type":"string"}},"required":["name","text"]}`,
			func(in struct{ Name, Text string }) (Target, runFn) {
				return Target{Kind: KindSkill, Name: in.Name}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					a, err := s.Skills.Save(ctx, int64(by), DeputyAgent, in.Name, in.Text, svc.SkillNewOrEdit)
					return Done{Summary: fmt.Sprintf("saved skill %s (version %d)", in.Name, a.Version), Path: "/skills/" + in.Name}, err
				}
			}),
	}
}

type listedSkill struct{ Name, Description string }

type listedSource struct {
	Source          string
	EveryRunGetsAll bool
	Skills          []listedSkill
	Unread          string `json:",omitempty"`
}

func skillSourceActions(s Services) []Action {
	const c = classInt
	src := func(name string) Target { return Target{Kind: KindSkillSource, Name: name} }
	return []Action{
		act("skill_sources_add", c, "skillsources.Add", "Add a git skill source. cred is the name of a credential the owner declared, or empty for a public repository.",
			`{"type":"object","properties":{"name":{"type":"string"},"url":{"type":"string"},"ref":{"type":"string"},"cred":{"type":"string"}},"required":["name","url"]}`,
			func(in struct{ Name, URL, Ref, Cred string }) (Target, runFn) {
				return src(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					a, err := s.SkillSources.Add(ctx, int64(by), in.Name, in.URL, in.Ref, in.Cred)
					return Done{Summary: "added skill source " + in.Name, Result: a.Fetch, Path: svc.SkillSourceHref(in.Name)}, err
				}
			}),
		act("skill_sources_fetch", c, "skillsources.Fetch", "Fetch a skill source again.", schemaName,
			func(in nameIn) (Target, runFn) {
				return src(in.Name), func(ctx context.Context, _ contract.ActorID) (Done, error) {
					ck, err := s.SkillSources.Fetch(ctx, in.Name)
					return Done{Summary: "fetched skill source " + in.Name, Result: ck, Path: svc.SkillSourceHref(in.Name)}, err
				}
			}),
		act("skill_sources_probe", c, "skillsources.Probe", "Check that a skill source can be reached, without changing it.", schemaName,
			func(in nameIn) (Target, runFn) {
				return src(in.Name), func(ctx context.Context, _ contract.ActorID) (Done, error) {
					ck, err := s.SkillSources.Probe(ctx, in.Name)
					return Done{Summary: "probed skill source " + in.Name, Result: ck, Path: svc.SkillSourceHref(in.Name)}, err
				}
			}),
		act("skill_sources_remove", c, "skillsources.Remove", "Remove a skill source: each agent and project that lists one of its skills gets a next version without them. Refused while a run is using it.", schemaName,
			func(in nameIn) (Target, runFn) {
				return src(in.Name), func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.SkillSources.Remove(ctx, int64(by), in.Name)
					return Done{Summary: "removed skill source " + in.Name, Path: "/integrations/skills"}, err
				}
			}),
	}
}
