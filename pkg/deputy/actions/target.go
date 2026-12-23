package actions

import (
	"context"
	"errors"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	envsvc "agent_orchestrator/pkg/service/environment"
)

// DeputyAgent is the deputy-owner's own agent (pkg/deputy.Agent; TestThePolicyNamesTheDeputysAgent holds the two together: pkg/deputy reaches pgx, this package must not).
const DeputyAgent = "deputy-owner"

// The kinds of target an action aims at.
const (
	KindAgent       = "agent"
	KindEnvironment = "environment"
	KindProject     = "project"
	KindWorkflow    = "workflow"
	KindProvider    = "provider"
	KindToolServer  = "tool_server"
	KindSkillSource = "skill_source"
	KindSetting     = "setting"
	KindCard        = "card"      // Name is the card key (PARA-3); the policy finds its project
	KindDeploy      = "deploy"    // Update Paranoia
	KindMove        = "card_move" // Name is the card key; any card but the system project's, where it may go is the workflow's
	KindCodeHost    = "code_host"
	KindSkill       = "skill" // Name is a local skill's
)

// Target is what an action's input aims at: a kind, a name, and the slug of the project it belongs to ("" for a global one). An environment is named by its project, or by its name (the
// template, the system project's). A project target is named by its project alone. A workflow is named by its slug, and the policy finds its project. Owned is set when the input itself
// claims a tool server the deputy-owner's own runs reach.
type Target struct {
	Kind, Name, Project string
	Owned               bool
}

// Policy is the one rule for what the deputy-owner may not touch: it judges a target before the action runs.
type Policy func(ctx context.Context, t Target) error

func keep(what string) error {
	return contract.Refuse(403, "refused: %s is the owner's. The deputy-owner does not change what it runs on or how it is held.", what)
}

// inputReachesDeputy is true for a tool server input that claims what the deputy-owner's runs get or what the owner holds: a seeded row, an agent's own server, or one for every run (a new
// all-runs server is given to every run, the deputy-owner's too, Compose; any transport is refused, not only http). What a stored server reaches is not guessed from its row: see deputyReaches.
func inputReachesDeputy(x integrations.ToolServer) bool {
	return x.Seeded || x.OwnerAgent != "" || x.AllRuns
}

// deputyReaches is the set of tool servers the deputy-owner's card-less runs in the system project get (its chats and checks there): what the service says such a run is given in the system project's environment (the
// one read of a run's inputs, the card-less key, over environment.Compose: the environment's Extra, every http all-runs server and the agent's own), and the one clause below. What it
// covers, so no clause of its own guesses it from the row: memory servers (all-runs, http), an agent's own server, Extra. What it does not cover, kept by PolicyOf: a seeded row (the
// install's) and any agent's own server (the agents' own, the owner's decision). A chat or check of the deputy-owner in an ordinary project gets that project's servers: those are the project's walls, which the owner has left open to the deputy-owner.
func deputyReaches(ctx context.Context, s Services) (map[int64]bool, error) {
	tools, err := s.Environments.CardLessTools(ctx, "", DeputyAgent)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for _, u := range tools {
		out[u.ID] = true
	}
	env, err := s.Environments.Find(ctx, envsvc.Ref{System: true})
	if err != nil {
		return nil, err
	}
	// The margin: a run with no card has no workflow node, so the plan gives it no slot's server; the system project's workflow is a workflow like any other, and a step of it may ask
	// for any slot, so every server the system environment answers a slot with is kept as well.
	for _, a := range env.Slots {
		if a.Server > 0 {
			out[a.Server] = true
		}
	}
	return out, nil
}

// PolicyOf is the policy over the services' reads. It keeps what the deputy-owner runs on and by: its own agent, the system project (whatever the kind of the target), the environment
// templates, and the tool servers its own runs reach. The owner decides what else is kept; it is added here, in this one function. Every other project, with its
// walls, is the deputy-owner's to change.
func PolicyOf(s Services) Policy {
	return func(ctx context.Context, t Target) error {
		if err := keepsSystemProject(ctx, s, t); err != nil {
			return err
		}
		switch t.Kind {
		case KindCard:
			return keepsCard(ctx, s, t.Name)
		case KindMove:
			project, err := s.Moves.CardProject(ctx, t.Name)
			if err != nil {
				return err
			}
			return keepsSystemProject(ctx, s, Target{Kind: KindProject, Project: project})
		case KindAgent:
			if t.Name == DeputyAgent {
				return keep("the agent " + DeputyAgent)
			}
		case KindEnvironment:
			c, err := s.Environments.Find(ctx, envsvc.Ref{Project: t.Project, Name: t.Name})
			if err != nil {
				return err
			}
			switch {
			case c.ProjectKind == environment.SystemProject:
				return keep("the system project's environment " + c.Name)
			case c.Kind == environment.KindTemplate:
				return keep("the environment template " + c.Name)
			}
		case KindProvider, KindSkillSource:
			return keepsWhatDeputyRunsWith(ctx, s, t)
		case KindSkill:
			return keepsDeputysSkills(ctx, s, t.Name)
		case KindToolServer:
			if t.Owned {
				return keep("a seeded tool server, one an agent owns or one for every run")
			}
			x, err := s.ToolServers.Get(ctx, t.Name)
			var ref contract.Refusal
			if errors.As(err, &ref) && ref.Code == 404 {
				return nil // a server that does not exist yet: the service decides
			}
			if err != nil {
				return err
			}
			if x.Seeded || x.OwnerAgent != "" {
				return keep("the tool server " + x.Name)
			}
			if err := keepsSystemProject(ctx, s, Target{Kind: KindProject, Project: x.Scope.Project}); err != nil {
				return err // a server scoped to the system project
			}
			reached, err := deputyReaches(ctx, s)
			if err != nil {
				return err
			}
			if reached[x.ID] {
				return keep("the tool server " + x.Name + ", which the deputy-owner's runs get,")
			}
		}
		return nil
	}
}

// keepsWhatDeputyRunsWith keeps the model provider of the deputy-owner's current version and the skill sources its skill list names: they are what it runs on, as its agent and its
// environment are. A skill is named <source>/<skill>, or by its bare name for the local source. It fails closed: a read that fails for any reason but "missing" refuses.
func keepsWhatDeputyRunsWith(ctx context.Context, s Services, t Target) error {
	v, _, err := s.Agents.Agent(ctx, DeputyAgent)
	if err != nil {
		if isMissing(err) {
			return nil // no such agent yet: the service decides
		}
		return err
	}
	if t.Kind == KindProvider && t.Name == v.Provider {
		return keep("the model provider " + t.Name + ", which the deputy-owner runs on,")
	}
	if t.Kind == KindSkillSource {
		for _, sk := range v.Skills {
			src, _, named := strings.Cut(sk, "/")
			if !named {
				src = "local"
			}
			if src == t.Name {
				return keep("the skill source " + t.Name + ", which holds a skill the deputy-owner runs with,")
			}
		}
	}
	return nil
}

// keepsDeputysSkills keeps the local skills the deputy-owner is given: its own list's, the system project environment's, and, while the source local gives every run all its
// skills, every local one (a new one too). It fails closed: a read that fails for any reason but "missing" refuses.
func keepsDeputysSkills(ctx context.Context, s Services, name string) error {
	given := "the skill " + name + ", which the deputy-owner is given,"
	v, _, err := s.Agents.Agent(ctx, DeputyAgent)
	if err != nil && !isMissing(err) {
		return err
	}
	// a list names a local skill as "x" or as "local/x" (ParseSkillName)
	listed := func(list []string) bool {
		return slices.ContainsFunc(list, func(l string) bool {
			source, skill, err := integrations.ParseSkillName(l)
			return err == nil && source == integrations.LocalSource && skill == name
		})
	}
	if listed(v.Skills) {
		return keep(given)
	}
	env, err := s.Environments.Find(ctx, envsvc.Ref{System: true})
	if err != nil {
		return err
	}
	if listed(env.Skills) {
		return keep(given)
	}
	local, err := s.SkillSources.Get(ctx, integrations.LocalSource)
	if err != nil {
		return err
	}
	if local.Source.AllSkills {
		return contract.Refuse(403, `refused: the skill source local has "Every run gets all its skills" on, so every local skill is one the deputy-owner is given, and it does not change what it runs on. The owner turns that off at /integrations/skills, or saves the skill at /integrations/skills/local.`)
	}
	return nil
}

// keepsSystemProject is the one rule for the system project: a target in it is refused, whatever its kind (its goals are the deputy-owner's own role text). The project is the target's, or
// for a workflow the one that owns it; the system project is found by its kind, never by a name. An environment is judged by its own lookup, which carries the project's kind.
func keepsSystemProject(ctx context.Context, s Services, t Target) error {
	project := t.Project
	if t.Kind == KindWorkflow {
		w, err := s.Workflows.Workflow(ctx, t.Name)
		if err != nil {
			if isMissing(err) {
				return nil // a workflow that does not exist yet: the service decides
			}
			return err
		}
		project = w.Owner
	}
	if project == "" || t.Kind == KindEnvironment {
		return nil
	}
	p, _, err := s.Projects.Page(ctx, project)
	if err != nil {
		if isMissing(err) {
			return nil
		}
		return err
	}
	if p.System {
		return keep("the system project " + project)
	}
	return nil
}

func isMissing(err error) bool {
	var ref contract.Refusal
	return errors.As(err, &ref) && ref.Code == 404
}

// keepsCard judges a card a triage aims at: it must be waiting in a Backlog, and that project must not be the system project. A card in a stage, running or blocked is the workflow's: it is
// moved (moves.go), not edited.
func keepsCard(ctx context.Context, s Services, key string) error {
	project, err := s.Cards.BacklogProject(ctx, key)
	if err != nil {
		return err
	}
	return keepsSystemProject(ctx, s, Target{Kind: KindProject, Project: project})
}
