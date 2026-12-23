package environment

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// skillTicks is every skill of every registered skill source (Resources → Skills), ticked as the environment lists it, and any listed skill its source does not
// have now, with why. The words are the sources whose skills cannot be listed.
func (s *Service) skillTicks(ctx context.Context, held []string) ([]SkillTick, []string) {
	if s.SkillSources == nil {
		return heldSkills(held, nil), []string{svc.NoSkillStore}
	}
	ls, err := s.SkillSources.List(ctx)
	if err != nil {
		return heldSkills(held, nil), []string{"The skill sources cannot be read: " + err.Error()}
	}
	var out []SkillTick
	var words []string
	for _, l := range ls {
		if l.Words != "" {
			words = append(words, l.Source.Name+": "+l.Words)
		}
		for _, k := range l.Skills {
			out = append(out, SkillTick{Name: k.Qualified(), Source: l.Source.Name, Skill: k.Name, Description: k.Description, Commit: short(l.Head), Selected: slices.Contains(held, k.Qualified())})
		}
	}
	return heldSkills(held, out), words
}

// heldSkills adds to ticks each held skill they do not list: what is in force is never hidden.
func heldSkills(held []string, ticks []SkillTick) []SkillTick {
	for _, h := range held {
		if !slices.ContainsFunc(ticks, func(t SkillTick) bool { return t.Name == h }) {
			src, sk, _ := integrations.ParseSkillName(h)
			ticks = append(ticks, SkillTick{Name: h, Source: src, Skill: sk, Selected: true, Note: "Held, but its source does not list it now: a run cannot be given it."})
		}
	}
	return ticks
}

func short(c string) string { return c[:min(12, len(c))] }

// fileTicks lists the secret files a run of this environment may be given (the one picker query, Credentials.Choices: class file, of the environment's project or shared,
// never another project's or a managed one), marked with what the environment holds; a held one the rule refuses now is listed with the rule's words.
func (s *Service) fileTicks(ctx context.Context, c environment.Current) ([]FileTick, error) {
	f := integrations.For{Use: integrations.UseEnvFile, Project: c.Project}
	cs, err := s.Credentials.Choices(ctx, f)
	if err != nil {
		return nil, err
	}
	held := map[int64]environment.FileUse{}
	for _, h := range c.Files {
		held[h.Secret] = h
	}
	var out []FileTick
	add := func(cr integrations.Credential, refusal string) {
		t := FileTick{ID: cr.ID, Name: cr.DisplayName(), Ref: cr.Name, Project: cr.Scope.Project, File: defaultFile(cr), Refusal: refusal}
		if h, ok := held[cr.ID]; ok {
			t.File, t.InRO, t.Selected = h.File, h.InRO, true
		}
		out = append(out, t)
	}
	for _, cr := range cs {
		add(cr, "")
	}
	for _, h := range c.Files {
		if slices.ContainsFunc(out, func(t FileTick) bool { return t.ID == h.Secret }) {
			continue
		}
		cr, err := s.Credentials.Allowed(ctx, h.Secret, f)
		if err == nil {
			continue
		}
		cr.ID = h.Secret
		if cr.Name == "" {
			cr.Name = "id " + strconv.FormatInt(h.Secret, 10)
		}
		add(cr, err.Error())
	}
	return out, nil
}

// defaultFile is the file name a secret is offered under: the credential's name, and its field when the entry has another than value.
func defaultFile(c integrations.Credential) string {
	n := c.DisplayName()
	if c.Label != "" && c.Vault.Field != "value" {
		n += "-" + c.Vault.Field
	}
	if !environment.SecretFileName(n) {
		n = strings.ReplaceAll(n, "/", "-")
	}
	return n
}

// stepName is a step as the owner reads it: its name, never its id.
func stepName(n environment.WorkflowNode) string {
	if n.Name == "" {
		return "a step"
	}
	return n.Name
}

// agentViews is each agent the workflow runs, with the nodes it runs and its provider's key and hosts (Resources → Models), read only.
func (s *Service) agentViews(ctx context.Context, nodes []environment.WorkflowNode, roles []environment.AgentRole) []AgentView {
	var out []AgentView
	for _, r := range roles {
		v := AgentView{AgentRole: r}
		for _, n := range nodes {
			if n.Agent == r.Name {
				v.Nodes = append(v.Nodes, stepName(n))
			}
		}
		if p, err := s.UoW.Read().Providers().Get(ctx, r.Provider); err == nil {
			v.KeyVar, v.Held, v.Hosts = integrations.EnvVarFor(p.Auth), integrations.KeyViaBroker(p.Auth, p.Key != nil), p.Hosts()
			if p.Key != nil {
				v.Key = p.Key.DisplayName()
			}
		}
		out = append(out, v)
	}
	return out
}
