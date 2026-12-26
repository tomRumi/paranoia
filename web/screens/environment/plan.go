package environment

import (
	"context"
	"html/template"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/domain/environment"
	envsvc "agent_orchestrator/pkg/service/environment"
	"agent_orchestrator/web/core"
)

// planView is one plan as the page and the run page draw it (template plan_block).
type planView struct {
	Plan    environment.RunPlan
	Fixes   []envsvc.Fix
	Mode    string // the mode in words
	Agent   string // the agent of the step ("" on the run page: the run page names it)
	Skills  []skillView
	Sources []string // the skill sources that give every run all their skills
	Egress  []egressView
	OnRun   bool // the run page: an unknown skill is said in words there, not as a problem
	Claude  bool // the harness is claude: it also loads the repository's own .claude/skills
	Project string
	CanEdit bool // the viewer may press a Retry (the owner)
}

type skillView struct {
	Name, Why, Href string // Href "": no skill source gives it, the page shows its name as text
}

// egressView is one host of the network block: the host, which runs may reach it in words, and why it is on the list.
type egressView struct{ Host, Who, Why string }

func egressWho(mode string) string {
	switch mode {
	case environment.EgressRO:
		return "read-only runs"
	case environment.EgressRW:
		return "read-write runs"
	}
	return "all runs"
}

func viewOf(project, agent string, p environment.RunPlan, fixes []envsvc.Fix, gone ...string) planView {
	v := planView{Plan: p, Fixes: fixes, Mode: modeWords(p.Mode), Agent: agent, Claude: strings.HasPrefix(p.Harness, "claude"), Project: project, OnRun: agent == ""}
	unknown := map[string]bool{}
	for _, g := range gone {
		unknown[g] = true
	}
	for _, f := range fixes {
		if f.Skill != "" {
			unknown[f.Skill] = true
		}
	}
	for _, k := range p.Skills {
		sv := skillView{Name: k.Name, Why: k.Why}
		if !unknown[k.Name] {
			sv.Href = envsvc.SkillHref(k.Name)
		}
		v.Skills = append(v.Skills, sv)
	}
	v.Sources = p.Sources
	for _, e := range p.Egress {
		v.Egress = append(v.Egress, egressView{Host: e.Host, Who: egressWho(e.Mode), Why: e.Why})
	}
	return v
}

// slotWhy is the reason a plan recorded for a tool server that a step's slot gave (environment.WhySlot): "slot target of node n8".
var slotWhy = regexp.MustCompile(`^slot (\S+) of node \S+$`)

// targetWhy is the reason for the tool server of a project's target (environment.WhyTarget): "target preview of node n8".
var targetWhy = regexp.MustCompile(`^target (\S+) of node \S+$`)

// whyWords is a plan's reason for a tool server in the owner's words: no node id, and "slot" said as what it is (the page of one step, so "this step").
func whyWords(why string) string {
	if m := targetWhy.FindStringSubmatch(why); m != nil {
		return `the project's target "` + m[1] + `"`
	}
	if m := slotWhy.FindStringSubmatch(why); m != nil {
		return `the tool server this step calls "` + m[1] + `"`
	}
	return why
}

// fromWords is where a plan line comes from, in the owner's words: the step (its slot), the agent (its own tool or role skill), the project (its environment or its target) or every run.
// agent is "" on the run page, which names it itself.
func fromWords(why, agent, project string) string {
	if m := targetWhy.FindStringSubmatch(why); m != nil {
		return fromTarget(m[1], project)
	}
	if m := slotWhy.FindStringSubmatch(why); m != nil {
		return "step: slot " + m[1] + "; project " + project
	}
	switch why {
	case environment.WhyEveryRun:
		return "every run"
	case environment.WhyOwn:
		if agent != "" {
			return "agent " + agent
		}
		return "the agent"
	case environment.WhyRole:
		if agent != "" {
			return "agent " + agent + " (role skill)"
		}
		return "the agent (role skill)"
	case environment.WhyEnv: // WhyProject is the same words
		return "project " + project + " (environment)"
	}
	return "project " + project
}

// fromTarget is where a target of a plan comes from: the project's, reached through the step's slot target.
func fromTarget(name, project string) string {
	return "step: slot target; project " + project + ": target " + name
}

func modeWords(m string) string {
	switch m {
	case "rw":
		return "read-write"
	case "ro":
		return "read-only"
	}
	return m
}

// nodeView is one step's block on the plan page.
type nodeView struct {
	envsvc.NodePlan
	View planView
}

// plans is /projects/{slug}/environment/plan: what a run of each step of the project's workflow would get now (design v3 M4 §3.4), problems first.
func (s *S) plans(w http.ResponseWriter, r *http.Request, u *core.User) {
	slug := r.PathValue("slug")
	cur, err := s.Env.Find(r.Context(), envsvc.Ref{Project: slug})
	if err != nil {
		s.missing(w, r, u, err)
		return
	}
	nps, err := s.Env.Plans(r.Context(), slug)
	if err != nil {
		s.missing(w, r, u, err)
		return
	}
	var nodes []nodeView
	var shared []envsvc.Fix // the problems of the whole project (a failed image build): said once on top, never under each step
	problems := 0
	for _, np := range nps {
		own := np.Fixes[:0:0]
		for _, f := range np.Fixes {
			switch {
			case !f.Shared:
				own = append(own, f)
			case !slices.Contains(shared, f):
				shared = append(shared, f)
			}
		}
		problems += len(own)
		nodes = append(nodes, nodeView{NodePlan: np, View: viewOf(slug, np.Node.Agent, np.Plan, own)})
	}
	problems += len(shared)
	data := map[string]any{"Project": slug, "Version": cur.Version, "Nodes": nodes, "Problems": problems, "Shared": planView{Fixes: shared, CanEdit: u.CanDecide()}}
	crumbs := []core.Crumb{{Label: "Projects", Href: "/projects"}, {Label: slug, Href: "/projects/" + slug}, {Label: "Container", Href: "/projects/" + slug + "/container"}, {Label: "What each run gets"}}
	s.render(w, r, u, 200, core.Page{Title: slug + ": what each run gets", Crumbs: crumbs, Body: s.body("plans", data)})
}

// runSection is the run page's "What this run got" (core.SlotRun): the plan its grant recorded, or, for a run from before plans were recorded, that in words.
func (s *S) runSection(ctx context.Context, _ *core.User, key string) (template.HTML, error) {
	run, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return "", err
	}
	v, err := s.Env.RunPlan(ctx, run)
	if err != nil || v.LogDeleted { // deleted with its session: its plan and grant are gone, so nothing is said about them
		return "", err
	}
	return s.body("run_plan", map[string]any{"R": v, "View": viewOf(v.Project, "", v.Plan, v.Fixes, v.Unknown...), "Got": receivedOf(v)}), nil
}

// receivedView is the run page's "Received": the launcher's half, the harness's half (once the run has ended), and each difference from the plan in words.
type receivedView struct {
	Image, Mounted, Egress                  string
	Reported                                bool
	Pending, NoReport                       bool // no harness half yet, the run still going; the run ended with none at all
	Source, Skills, Repo, Tools, Files, Env string
	OwnTools                                string // the tools without the product's own (environment.Received.OwnTools)
	Unlisted                                string // the hidden skills the harness did not list (environment.Received.Unlisted), "" when none
	Always                                  int
	Diffs                                   []string
	Matches                                 bool
}

func receivedOf(v envsvc.RunView) *receivedView {
	r := v.Received
	if r == nil {
		return nil
	}
	g := &receivedView{Image: r.Launcher.Image, Mounted: listWords(r.Launcher.Skills), Egress: listWords(r.Launcher.Egress), Reported: r.Reported(), Source: r.Source,
		Skills: listWords(r.Delivered()), Repo: listWords(r.RepoSkills), Tools: listWords(r.Tools), OwnTools: listWords(r.OwnTools()), Files: listWords(r.SecretFiles), Env: listWords(r.EnvNames),
		Always: len(r.Always)}
	none := !r.Reported() && r.Invalid == ""
	g.NoReport, g.Pending = v.Ended && none, !v.Ended && none
	g.Matches = v.Recorded && len(v.Mismatches) == 0 && r.Invalid == "" && !g.NoReport
	if u := r.Unlisted(); len(u) > 0 && r.Reported() {
		g.Unlisted = listWords(u)
	}
	if r.Invalid != "" { // reported, but unusable: shown with the plan or without one
		g.Diffs = append(g.Diffs, "The harness reported, and its report cannot be used: "+r.Invalid+". Its half is not compared with the plan.")
	}
	for _, m := range v.Mismatches {
		if m.What == environment.HarnessReport {
			continue
		}
		if m.Planned {
			g.Diffs = append(g.Diffs, "Planned and not received: "+m.What+" "+m.Name+".")
		} else {
			g.Diffs = append(g.Diffs, "Received and not planned: "+m.What+" "+m.Name+".")
		}
	}
	return g
}

func listWords(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}
