package actions

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	dagents "agent_orchestrator/pkg/domain/agents"
	svc "agent_orchestrator/pkg/service/agents"
)

func agentActions(s Services) []Action {
	return append(append(agentReads(s), agentSaves(s)...), agentCreate(s))
}

// configOf is an agent's saved version in the shape agents_save_config takes, so a read can be edited and written back.
func configOf(v dagents.Version) svc.Config {
	c := svc.Config{Provider: v.Provider, Model: v.Choice(), Effort: v.Effort, Harness: v.Harness, SubagentModel: v.SubagentModel,
		Perms: dagents.PermsForm{Fields: v.Permissions.Fields, Actions: map[string][]string{}}}
	if v.MaxTurns > 0 {
		c.MaxTurns = strconv.Itoa(v.MaxTurns)
	}
	for k, on := range v.Permissions.Actions {
		c.Perms.Actions[k] = []string{"off"}
		if on {
			c.Perms.Actions[k] = []string{"off", "on"}
		}
	}
	sk := strings.Join(v.Skills, ", ")
	c.Skills = &sk
	return c
}

func agentReads(s Services) []Action {
	const c = "agents"
	return []Action{
		read(c+"_get", c, "agents.Agent", "Read an agent's current version: its instructions and its config in the shape agents_save_config takes. The deputy-owner's own agent is refused.",
			`{"type":"object","properties":{"agent":{"type":"string"}},"required":["agent"]}`,
			func(in struct{ Agent string }) (Target, runFn) {
				return Target{Kind: KindAgent, Name: in.Agent}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					v, _, err := s.Agents.Agent(ctx, in.Agent)
					return Done{Summary: fmt.Sprintf("agent %s, version %d", in.Agent, v.Version), Result: struct {
						Agent, Instructions string
						Version             int
						Config              svc.Config
					}{in.Agent, v.Instructions, v.Version, configOf(v)}}, err
				}
			}),
		read(c+"_get_common", c, "agents.Common", "Read the instructions every agent gets.", `{"type":"object","properties":{}}`,
			func(struct{}) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "common instructions"}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					r, err := s.Agents.Common(ctx)
					return Done{Summary: fmt.Sprintf("common instructions, version %d", r.Version), Result: r}, err
				}
			}),
		read(c+"_get_project", c, "agents.Project", "Read a project's own instructions. The system project's are refused: they are the deputy-owner's own.", `{"type":"object","properties":{"project":{"type":"string"}},"required":["project"]}`,
			func(in struct{ Project string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, _ contract.ActorID) (Done, error) {
					r, err := s.Agents.Project(ctx, in.Project)
					return Done{Summary: fmt.Sprintf("instructions of project %s, version %d", in.Project, r.Version), Result: r}, err
				}
			}),
	}
}

func agentSaves(s Services) []Action {
	const c = "agents"
	return []Action{
		act(c+"_save_instructions", c, "agents.SaveInstructions", "Save an agent's instructions as its next version. The text replaces the instructions whole (read them first with agents_get).",
			`{"type":"object","properties":{"agent":{"type":"string"},"text":{"type":"string"}},"required":["agent","text"]}`,
			func(in struct{ Agent, Text string }) (Target, runFn) {
				return Target{Kind: KindAgent, Name: in.Agent}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, err := s.Agents.SaveInstructions(ctx, by, in.Agent, in.Text)
					return Done{Summary: fmt.Sprintf("saved the instructions of %s as version %d", in.Agent, v), Path: "/agents/" + in.Agent + "/instructions"}, err
				}
			}),
		act(c+"_save_config", c, "agents.SaveConfig", "Save an agent's config as its next version: provider, model, effort, harness, subagent model, max turns, skills, permissions. Fields you omit are cleared (an empty MaxTurns is no cap, an empty SubagentModel none); an omitted Skills or a permission key you leave out is kept. Read the config first with agents_get and send it back edited.",
			`{"type":"object","properties":{"agent":{"type":"string"},"config":{"type":"object","description":"field names as written here","properties":{"Provider":{"type":"string"},"Model":{"type":"string"},"Effort":{"type":"string"},"Harness":{"type":"string"},"SubagentModel":{"type":"string"},"MaxTurns":{"type":"string","description":"empty: no cap"},"Perms":{"type":"object","properties":{"Fields":{"type":"object"},"Actions":{"type":"object"}}},"Skills":{"type":"string","description":"omit to keep the saved skills"}}}},"required":["agent","config"]}`,
			func(in struct {
				Agent  string
				Config svc.Config
			}) (Target, runFn) {
				return Target{Kind: KindAgent, Name: in.Agent}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, err := s.Agents.SaveConfig(ctx, by, in.Agent, in.Config)
					return Done{Summary: fmt.Sprintf("saved the config of %s as version %d", in.Agent, v), Path: "/agents/" + in.Agent + "/config"}, err
				}
			}),
		act(c+"_save_common", c, "agents.SaveCommon", "Save the instructions every agent gets, as the next version. The text replaces them whole (read them first with agents_get_common).",
			`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`,
			func(in struct{ Text string }) (Target, runFn) {
				return Target{Kind: KindSetting, Name: "common instructions"}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, err := s.Agents.SaveCommon(ctx, by, in.Text)
					return Done{Summary: fmt.Sprintf("saved the common instructions as version %d", v), Path: "/agents/common"}, err
				}
			}),
		act(c+"_save_project", c, "agents.SaveProject", "Save a project's own instructions, as its next version. The system project's are refused: they are the deputy-owner's own. The text replaces them whole (read them first with agents_get_project).",
			`{"type":"object","properties":{"project":{"type":"string"},"text":{"type":"string"}},"required":["project","text"]}`,
			func(in struct{ Project, Text string }) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					v, err := s.Agents.SaveProject(ctx, by, in.Project, in.Text)
					return Done{Summary: fmt.Sprintf("saved the instructions of project %s as version %d", in.Project, v), Path: "/projects/" + in.Project + "/instructions"}, err
				}
			}),
	}
}

// agentCreate makes a new agent, blank or as a copy. The policy judges its name (the deputy-owner's own agent is never made or replaced); a copy of the deputy-owner's agent is refused here,
// as it would hand its instructions and config to a row the deputy-owner may read.
func agentCreate(s Services) Action {
	const c = "agents"
	return act(c+"_create", c, "agents.Create", "Create an agent as version 1: blank (provider, model, harness and instructions) or as a copy of another agent's current version (copy_of; the provider, model, harness and instructions are then not read). A blank agent starts with read-only permissions; set them with agents_save_config. The deputy-owner's own agent is neither made nor copied.",
		`{"type":"object","properties":{"name":{"type":"string"},"role_summary":{"type":"string"},"move_role":{"type":"string","description":"a role an existing agent carries; empty for none"},"copy_of":{"type":"string"},"provider":{"type":"string"},"model":{"type":"string"},"harness":{"type":"string"},"instructions":{"type":"string"}},"required":["name"]}`,
		func(in struct {
			Name         string `json:"name"`
			RoleSummary  string `json:"role_summary"`
			MoveRole     string `json:"move_role"`
			CopyOf       string `json:"copy_of"`
			Provider     string `json:"provider"`
			Model        string `json:"model"`
			Harness      string `json:"harness"`
			Instructions string `json:"instructions"`
		}) (Target, runFn) {
			return Target{Kind: KindAgent, Name: in.Name}, func(ctx context.Context, by contract.ActorID) (Done, error) {
				if in.CopyOf == DeputyAgent {
					return Done{}, keep("the agent " + DeputyAgent)
				}
				_, err := s.Agents.Create(ctx, by, svc.NewAgent{Name: in.Name, RoleSummary: in.RoleSummary, MoveRole: in.MoveRole, CopyOf: in.CopyOf, Provider: in.Provider, Model: in.Model, Harness: in.Harness, Instructions: in.Instructions})
				return Done{Summary: "created the agent " + in.Name, Path: "/agents/" + in.Name + "/config"}, err
			}
		})
}
