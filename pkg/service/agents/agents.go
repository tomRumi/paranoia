// Package agents is the service behind an agent's instructions and Config and the common and project instructions (design v3 M5). Every rule a save is held to lives here, so the page and
// any other caller (the deputy-owner) get the same checks, the same history row and the same refusals. It imports the domain only: the store is behind domain/agents.UnitOfWork.
package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
)

// Service reads and saves agents' versions.
type Service struct {
	UoW agents.UnitOfWork
	// Memory gives a saved agent its memory tokens (pkg/provision P); nil: this instance makes none.
	Memory Memory
}

// Memory is what a new agent needs of the memory service; both do nothing where none is connected.
type Memory interface {
	CheckName(ctx context.Context, name string) error
	AfterSave(ctx context.Context) // never fails a save
}

const versionsShown = 20

// SetupNote is the note a version written from the Setup pages carries.
const SetupNote = "setup page"

// Config is the Config form as it was posted. Perms is the matrix as posted over the agent's current one; Skills nil: the form did not carry the field (an older form or script), and the
// saved skills are kept.
type Config struct {
	Provider, Model, Effort, Harness, SubagentModel string
	MaxTurns                                        string // "" = no turn cap
	Perms                                           agents.PermsForm
	Skills                                          *string
}

// Reach is an agent's four switches of reach (domain Version.OpenWeb, AcceptTokenExposure, NoToolServers, Browser).
type Reach struct{ OpenWeb, AcceptTokenExposure, NoToolServers, Browser bool }

// Agent is the current version of the agent and its version list, for its pages.
func (s *Service) Agent(ctx context.Context, name string) (agents.Version, []agents.VersionRow, error) {
	r := s.UoW.Read().Agents()
	v, err := r.Current(ctx, name)
	if err != nil {
		return v, nil, err
	}
	vs, err := r.Versions(ctx, name, versionsShown)
	return v, vs, err
}

// SaveInstructions saves the agent's instructions as its next version. A text equal to the current one is refused, and so is an empty one.
func (s *Service) SaveInstructions(ctx context.Context, by contract.ActorID, name, text string) (int, error) {
	text = agents.CleanText(text)
	return s.newVersion(ctx, by, name, "instructions saved", func(_ agents.Repos, v *agents.Version) error {
		if text == strings.TrimSpace(v.Instructions) {
			return contract.Refuse(422, "Nothing changed: these are the instructions of version %d.", v.Version)
		}
		v.Instructions = text
		return nil
	})
}

// SaveConfig saves the agent's Config (provider, model, effort, harness, caps, skills, permissions) as its next version, held to the rules of agents.Version.Check.
func (s *Service) SaveConfig(ctx context.Context, by contract.ActorID, name string, in Config) (int, error) {
	return s.newVersion(ctx, by, name, "config saved", func(r agents.Repos, v *agents.Version) error {
		p, ok, err := r.Agents().ProviderByName(ctx, in.Provider)
		if err != nil {
			return err
		}
		if !ok {
			return contract.Refuse(422, "Provider %q does not exist.", in.Provider)
		}
		v.ProviderID, v.Effort, v.Harness = p.ID, in.Effort, in.Harness
		v.Model, v.ModelFamily = agents.ParseChoice(in.Model)
		v.SubagentModel = strings.TrimSpace(in.SubagentModel)
		v.MaxTurns = 0 // empty: no cap
		if t := strings.TrimSpace(in.MaxTurns); t != "" {
			n, err := strconv.Atoi(t)
			if err != nil {
				return contract.Refuse(422, "Max turns is a number, or empty for no turn cap.")
			}
			v.MaxTurns = n
		}
		v.Permissions = in.Perms.Apply(v.Permissions)
		if in.Skills != nil {
			sk, err := agents.ParseSkills(*in.Skills)
			if err != nil {
				return err
			}
			v.Skills = sk
		}
		return nil
	})
}

// newVersion is the ONE way an agent's instructions or Config change: read the current version, let change edit a copy, check the result, write it as the next version, make it current,
// leave a history row. The version a running run holds is never touched.
func (s *Service) newVersion(ctx context.Context, by contract.ActorID, name, summary string, change func(agents.Repos, *agents.Version) error) (int, error) {
	return s.newVersionAs(ctx, by, name, "agent.saved", func() string { return summary }, change)
}

// newVersionAs is newVersion with the history action named (the reach of an agent is its own action).
func (s *Service) newVersionAs(ctx context.Context, by contract.ActorID, name, action string, summary func() string, change func(agents.Repos, *agents.Version) error) (int, error) {
	if by <= 0 {
		return 0, contract.Refuse(400, "a change needs the actor who made it")
	}
	var next int
	err := s.UoW.Do(ctx, func(ctx context.Context, r agents.Repos) error {
		v, err := r.Agents().Current(ctx, name)
		if err != nil {
			return err
		}
		before := v
		if err := change(r, &v); err != nil {
			return err
		}
		if strings.TrimSpace(v.Instructions) == "" {
			return contract.Refuse(422, "The instructions cannot be empty: an agent with nothing to follow is not started.")
		}
		if err := s.check(ctx, r.Agents(), &v); err != nil {
			return err
		}
		v.Version, v.Note = before.Version+1, SetupNote
		if err := r.Agents().Save(ctx, v, int64(by)); err != nil {
			return err
		}
		next = v.Version
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: action, Summary: fmt.Sprintf("%s: %s (version %d)", name, summary(), next),
			Before: shape(before), After: shape(v)})
	})
	return next, err
}

// shape is the part of a version the history row keeps.
func shape(v agents.Version) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"version": v.Version, "provider": v.Provider, "model": v.Model, "model_family": v.ModelFamily, "harness": v.Harness, "effort": v.Effort, "open_web": v.OpenWeb, "accept_token_exposure": v.AcceptTokenExposure, "no_tool_servers": v.NoToolServers, "browser": v.Browser})
	return b
}

// check reads what the Config is held against and holds it to it; it also sets v.Provider to the provider's own name.
func (s *Service) check(ctx context.Context, r agents.AgentRepo, v *agents.Version) error {
	p, ok, err := r.ProviderByID(ctx, v.ProviderID)
	if err != nil {
		return err
	}
	if !ok {
		return contract.Refuse(422, "That provider does not exist.")
	}
	v.Provider = p.Name
	f := agents.Facts{Provider: p}
	if !p.Enabled {
		return v.Check(f)
	}
	if f.Offered, err = r.EnabledModels(ctx, p.Name); err != nil {
		return err
	}
	if v.ModelFamily != "" { // re-picked at every save, so a saved id that was switched off since does not stop one
		if v.Model = agents.LatestModel(v.ModelFamily, f.Offered); v.Model == "" {
			return contract.Refuse(422, "%s", agents.NoLatestWords(v.ModelFamily, p.Name))
		}
	}
	if v.SubagentModel != "" {
		if f.SubagentOwners, err = r.ModelOwners(ctx, v.SubagentModel); err != nil {
			return err
		}
	}
	if f.Harness, err = r.Harness(ctx, v.Harness); err != nil {
		return err
	}
	return v.Check(f)
}

// SaveReach saves the agent's reach as its next version. Nothing but the owner's own page calls it (the deputy-owner's gateway has no action for it, and SaveConfig keeps the switches as
// they were), and the history row names every switch.
func (s *Service) SaveReach(ctx context.Context, by contract.ActorID, name string, in Reach) (int, error) {
	words := func() string { return reachWords(in) }
	return s.newVersionAs(ctx, by, name, "agent.reach", words, func(r agents.Repos, v *agents.Version) error {
		// An acceptance that means nothing is stored as off: without open web, or when the broker keeps the key (the form hides the box then, and a hidden box is still posted).
		if in.AcceptTokenExposure {
			p, ok, err := r.Agents().ProviderByID(ctx, v.ProviderID)
			if err != nil {
				return err
			}
			in.AcceptTokenExposure = in.OpenWeb && ok && integrations.TokenInContainer(integrations.AuthKind(p.Auth))
		}
		if in.AcceptTokenExposure && !in.NoToolServers { // the 9A rule: a run that can write never holds the token in the open (cmd/ao openEgress checks the same, with the run's mode)
			return contract.Refuse(422, "Accepting the token exposure needs no tool servers: only an agent that can change nothing (it reads and answers, as the researcher does) may hold its token in a container that reaches the open web.")
		}
		if v.OpenWeb == in.OpenWeb && v.AcceptTokenExposure == in.AcceptTokenExposure && v.NoToolServers == in.NoToolServers && v.Browser == in.Browser {
			return contract.Refuse(422, "Nothing changed: these are the switches of version %d.", v.Version)
		}
		v.OpenWeb, v.AcceptTokenExposure, v.NoToolServers, v.Browser = in.OpenWeb, in.AcceptTokenExposure, in.NoToolServers, in.Browser
		return nil
	})
}

// reachWords is the history line for a save of the switches: each one in plain words.
func reachWords(in Reach) string {
	web, tok, tools := "no open web access", "", "tool servers as the environment lists them"
	if in.OpenWeb {
		web = "open web access"
		tok = ", and open web is refused for a run that holds a secret"
		if in.AcceptTokenExposure {
			tok = ", accepts that its token is exposed"
		}
	}
	if in.NoToolServers {
		tools = "no tool servers"
	}
	if in.Browser {
		tools += ", browser sandbox profile"
	}
	return "reach saved: " + web + tok + ", " + tools
}
