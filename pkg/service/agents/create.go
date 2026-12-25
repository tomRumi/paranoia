package agents

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
)

// NewAgent is what Create takes. CopyOf names an agent whose current version (model, harness, skills, permissions, instructions) the new one starts as; with it the Provider, Model,
// Harness and Instructions are not read. Without it they are the blank agent's, and its permissions start read-only with every action off. MoveRole is the role a workflow gives the
// agent's steps to ("" for none; a copy keeps its source's when none is given).
type NewAgent struct {
	Name, RoleSummary, MoveRole, CopyOf    string
	Provider, Model, Harness, Instructions string
}

// List is the agents that are not archived, by name.
func (s *Service) List(ctx context.Context) ([]agents.Summary, error) {
	return s.UoW.Read().Agents().List(ctx)
}

// MoveRoles are the move roles a new agent may be given: the ones the agents carry, which the workflows' steps are written for.
func (s *Service) MoveRoles(ctx context.Context) ([]string, error) {
	all, err := s.UoW.Read().Agents().MoveRoles(ctx)
	return slices.DeleteFunc(all, func(r string) bool { return r == agents.DeputyRole }), err
}

// Create makes an agent with its version 1 in one unit, held to the rules of every version (agents.Version.Check) and the name rule, and leaves a history row. The new version's number is
// returned (1).
func (s *Service) Create(ctx context.Context, by contract.ActorID, in NewAgent) (int, error) {
	if by <= 0 {
		return 0, contract.Refuse(400, "a change needs the actor who made it")
	}
	in.Name, in.RoleSummary, in.MoveRole = strings.TrimSpace(in.Name), strings.TrimSpace(in.RoleSummary), strings.TrimSpace(in.MoveRole)
	if err := agents.CheckName(in.Name); err != nil {
		return 0, err
	}
	if s.Memory != nil {
		if err := s.Memory.CheckName(ctx, in.Name); err != nil {
			return 0, err
		}
	}
	err := s.UoW.Do(ctx, func(ctx context.Context, r agents.Repos) error {
		if err := s.nameFree(ctx, r.Agents(), in.Name); err != nil {
			return err
		}
		v, role, err := s.firstVersion(ctx, r.Agents(), in)
		if err != nil {
			return err
		}
		if v.AgentID, err = r.Agents().Create(ctx, in.Name, in.RoleSummary, role); err != nil {
			return err
		}
		v.Name, v.Version = in.Name, 1
		if err := r.Agents().Save(ctx, v, int64(by)); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "agent.created", Summary: fmt.Sprintf("%s: agent created (version 1)", in.Name), After: shape(v)})
	})
	if err == nil && s.Memory != nil {
		s.Memory.AfterSave(ctx)
	}
	return 1, err
}

// nameFree refuses a name that is in use, in words.
func (s *Service) nameFree(ctx context.Context, r agents.AgentRepo, name string) error {
	use, err := r.NameUse(ctx, name)
	switch {
	case err != nil:
		return err
	case use == agents.UseAgent:
		return contract.Refuse(422, "There is already an agent named %q.", name)
	case use == agents.UseArchived:
		return contract.Refuse(422, "An archived agent is named %q; its name stays taken. Pick another name.", name)
	case use != "":
		return contract.Refuse(422, "The name %q is used by something that is not an agent. Pick another name.", name)
	}
	return nil
}

// firstVersion is the new agent's version 1 and its move role: a copy of the source's current version, or the blank agent the form describes. Either is checked like any saved version.
func (s *Service) firstVersion(ctx context.Context, r agents.AgentRepo, in NewAgent) (agents.Version, string, error) {
	roles, err := r.MoveRoles(ctx)
	if err != nil {
		return agents.Version{}, "", err
	}
	roles = slices.DeleteFunc(roles, func(x string) bool { return x == agents.DeputyRole })
	if in.MoveRole != "" && !slices.Contains(roles, in.MoveRole) {
		return agents.Version{}, "", contract.Refuse(422, "No agent carries the move role %q. Pick one of: %s, or none.", in.MoveRole, strings.Join(roles, ", "))
	}
	var v agents.Version
	role := in.MoveRole
	if in.CopyOf != "" {
		if v, err = r.Current(ctx, in.CopyOf); err != nil {
			return v, "", err
		}
		v.Note = "copy of " + in.CopyOf
		v.OpenWeb, v.AcceptTokenExposure, v.NoToolServers, v.Browser = false, false, false, false // the reach is the owner's to give, per agent: a copy starts with none
		if role == "" {
			if role, err = r.MoveRoleOf(ctx, in.CopyOf); err != nil {
				return v, "", err
			}
		}
	} else {
		p, ok, err := r.ProviderByName(ctx, in.Provider)
		switch {
		case err != nil:
			return v, "", err
		case !ok:
			return v, "", contract.Refuse(422, "Provider %q does not exist.", in.Provider)
		}
		model, family := agents.ParseChoice(in.Model)
		v = agents.Version{ProviderID: p.ID, Model: model, ModelFamily: family, Effort: "medium", Harness: in.Harness, Instructions: agents.CleanText(in.Instructions), Skills: []string{}, Note: SetupNote,
			Permissions: readOnly()}
		if in.Harness == "" {
			return v, "", contract.Refuse(422, "Pick a harness: the program that runs the agent.")
		}
	}
	if role == agents.DeputyRole {
		return v, "", contract.Refuse(422, "The deputy-owner is the one agent with the move role %s. Copy another agent, or pick another role.", agents.DeputyRole)
	}
	if strings.TrimSpace(v.Instructions) == "" {
		return v, "", contract.Refuse(422, "The instructions cannot be empty: an agent with nothing to follow is not started.")
	}
	return v, role, s.check(ctx, r, &v)
}

// readOnly is the permission matrix a blank agent starts with: every field read-only, every action off. The Config page widens it.
func readOnly() contract.Perms {
	f := agents.PermsForm{Fields: map[string]string{}, Actions: map[string][]string{}}
	for _, k := range contract.PermFields {
		f.Fields[k] = "ro"
	}
	for _, k := range contract.PermActions {
		f.Actions[k] = []string{"off"}
	}
	return f.Apply(contract.Perms{})
}
