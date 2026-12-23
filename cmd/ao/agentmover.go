package main

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	dagents "agent_orchestrator/pkg/domain/agents"
	agsvc "agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/pkg/service/integrations"
)

// agentMover is what a Remove in Integrations asks of the agents service (integrations.AgentMover): each change is the agent's next version, saved through the same SaveConfig the
// agent's Config page uses, so it is held to the same rules and leaves the same history row. The version a running run holds is never touched.
type agentMover struct{ svc *agsvc.Service }

// MoveModel writes the agent's next version with what held from moved to to, in the field that holds it: the model when the agent's own model is from, the subagent model when that
// is (a subagent model is a model of the agent's own provider, so it follows to a model of the same provider and is cleared when the agent moves to another provider).
func (m agentMover) MoveModel(ctx context.Context, by int64, agent string, from, to integrations.ModelRef) error {
	v, _, err := m.svc.Agent(ctx, agent)
	if err != nil {
		return err
	}
	on := v.Provider == from.Provider
	mainHeld := on && (from.Model == "" || (v.ModelFamily == "" && v.Model == from.Model)) // removing one model leaves "Latest" as it is
	subHeld := on && v.SubagentModel != "" && (from.Model == "" || v.SubagentModel == from.Model)
	in := configOf(v.Effort, v.Harness, v.MaxTurns)
	in.Provider, in.Model, in.SubagentModel = v.Provider, v.Choice(), v.SubagentModel
	if mainHeld {
		in.Provider, in.Model = to.Provider, to.Model
		if v.ModelFamily != "" && dagents.Family(to.Model) == v.ModelFamily {
			in.Model = v.Choice()
		}
	}
	switch {
	case in.Provider != v.Provider:
		in.SubagentModel = ""
	case subHeld:
		in.SubagentModel = to.Model
	}
	_, err = m.svc.SaveConfig(ctx, contract.ActorID(by), agent, in)
	return err
}

// DropSkills writes the agent's next version without the skills of the source (a bare name is local's).
func (m agentMover) DropSkills(ctx context.Context, by int64, agent, source string) error {
	v, _, err := m.svc.Agent(ctx, agent)
	if err != nil {
		return err
	}
	keep := slices.DeleteFunc(slices.Clone(v.Skills), func(s string) bool {
		src, _, ok := strings.Cut(s, "/")
		return (ok && src == source) || (!ok && source == "local")
	})
	joined := strings.Join(keep, " ")
	in := configOf(v.Effort, v.Harness, v.MaxTurns)
	in.Provider, in.Model, in.SubagentModel, in.Skills = v.Provider, v.Choice(), v.SubagentModel, &joined
	_, err = m.svc.SaveConfig(ctx, contract.ActorID(by), agent, in)
	return err
}

// configOf is the Config form's fields an agent's version carries over; its permissions are not posted, so SaveConfig keeps them.
func configOf(effort, harness string, maxTurns int) agsvc.Config {
	in := agsvc.Config{Effort: effort, Harness: harness}
	if maxTurns > 0 {
		in.MaxTurns = strconv.Itoa(maxTurns)
	}
	return in
}
