package environment

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// NodePlan is what a run of one step of the project's workflow would get if it started now (design v3 M4 §3.4): the plan the grant would record, its problems first, each
// with the field that fixes it.
type NodePlan struct {
	Node  environment.WorkflowNode
	Plan  environment.RunPlan
	Fixes []Fix
	Error string // the plan cannot be made for this step (its agent is missing), in words; Plan is empty then
}

// Fix is one problem of a plan and where it is fixed: the page and field, and a link to it.
type Fix struct {
	Text, Field, Href string
	Skill             string // the skill this problem is about (no skill source gives it): the page shows that skill as text, never a link
	Retry             string // a POST address that tries again (the owner's); "" for a problem with no Retry
	Shared            bool   // a problem of the whole project, not of one step: the plan page says it once on top, not under each step
}

// RunView is what the run page shows of a run's plan: the plan its grant recorded, or, for a run started before plans were recorded, only the version it started with; then
// what the run received (design v3 M4 §3.3) and how that differs from the plan (Compare: none is "Matches the plan").
type RunView struct {
	Run        int64
	Project    string
	Recorded   bool
	EnvVersion int
	Plan       environment.RunPlan
	Fixes      []Fix
	Received   *environment.Received // nil: nothing recorded (a run from before, or one not yet prepared)
	Mismatches []environment.Mismatch
	Ended      bool     // the run has ended
	LogDeleted bool     // deleted with its session
	Unknown    []string // recorded skills no skill source gives today: the run page says so in words, never as a problem (a run that succeeded does not grow one later)
}

// Plans is one plan per agent and gate step of the project's current workflow, in graph order, each computed as a run of that step would be now: the would-be key of the
// one read (store.PlanInputs) and the one rule (environment.Compose), the same the grant records on a run.
func (s *Service) Plans(ctx context.Context, project string) ([]NodePlan, error) {
	r := s.UoW.Read().Environments()
	nodes, _, err := r.Workflow(ctx, project)
	if err != nil {
		return nil, err
	}
	img := &imageFacts{r: r, project: project}
	folder, evidence, goals := s.folderFix(ctx, r, project), s.evidenceFix(ctx, project), s.goalsFix(ctx, project)
	out := make([]NodePlan, 0, len(nodes))
	for _, n := range nodes {
		if n.Agent == "" { // an owner gate: the owner answers it, no run starts for it, so there is nothing to give
			continue
		}
		np := NodePlan{Node: n}
		in, err := r.PlanInputs(ctx, project, n.ID)
		if err != nil {
			np.Error = noPlanWords
			np.Fixes = []Fix{{Text: noPlanWords, Field: "the step's agent, on the workflow", Href: "/projects/" + project + "/workflow"}}
		} else {
			np.Plan = environment.Compose(in)
			np.Fixes = append(Fixes(project, np.Plan), s.honest(ctx, img, project, n, np.Plan)...)
		}
		if goals != nil { // every run starts from the goals
			np.Fixes = append(np.Fixes, *goals)
		}
		if evidence != nil { // a tester's pass is judged by the project's evidence kind: said on the plan, once, as the project page says it
			np.Fixes = append(np.Fixes, *evidence)
		}
		if folder != nil { // a run of any step needs the project's memory and vault: the plan page says so on each
			np.Fixes = append(np.Fixes, *folder)
		}
		out = append(out, np)
	}
	return out, nil
}

// CardLessTools are the tool servers a run with no card of agent (a chat, a check) is given in the project's environment now (an empty project is the system project's): the card-less
// key of the one read (store.PlanInputs) and the one rule (environment.Compose), the same the grant records on such a run.
// The tool servers do not depend on the mode (but a brainstorm run is given no all-runs server, which no run with no card is); the narrowest mode is read.
func (s *Service) CardLessTools(ctx context.Context, project, agent string) ([]environment.ToolUse, error) {
	in, err := s.UoW.Read().Environments().CardLessPlanInputs(ctx, project, agent, "ro")
	if err != nil {
		return nil, err
	}
	return environment.Compose(in).Tools, nil
}

// ProjectFixes are the problems of a project's whole workflow, once each: the same findings as the plan page (Plans), the one place that judges them. The project overview, the
// Projects list and the Environment summary read this and nothing else, so no page says the project is ready while the plan page lists a problem. An error is returned, never
// an empty list.
func (s *Service) ProjectFixes(ctx context.Context, project string) ([]Fix, error) {
	plans, err := s.Plans(ctx, project)
	if err != nil {
		return nil, err
	}
	var out []Fix
	seen := map[Fix]bool{}
	if f := s.folderFix(ctx, s.UoW.Read().Environments(), project); f != nil { // also for a workflow with no step to carry it
		seen[*f] = true
		out = append(out, *f)
	} else { // an unfinished folder lacks every token and says so itself
		for _, f := range s.memoryFixes(ctx, project) {
			seen[f] = true
			out = append(out, f)
		}
	}
	if f := s.goalsFix(ctx, project); f != nil { // also for a workflow with no step to carry it
		seen[*f] = true
		out = append(out, *f)
	}
	if f := s.deputyFix(ctx); f != nil { // the deputy-owner is no step of the workflow: the plan page has none to say it under
		seen[*f] = true
		out = append(out, *f)
	}
	for _, np := range plans {
		for _, f := range np.Fixes {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// memoryFixes are the memory tokens missing for the project's agents; a check that cannot be made is a problem, never green.
func (s *Service) memoryFixes(ctx context.Context, project string) []Fix {
	if s.MemoryLacks == nil {
		return nil
	}
	fixes, err := s.MemoryLacks(ctx, project)
	if err != nil {
		return []Fix{{Text: "Whether every agent has its memory token here could not be read now. Open the project to see.", Field: "Project → Memory tokens", Href: "/projects/" + project + "#memory-tokens"}}
	}
	return fixes
}

// evidenceFix is the problem of a project whose workflow has a tester and whose evidence kind can judge no pass (wfbind.EvidenceGap, the one check the turn-on and the creation use
// too); nil when there is none. A check that cannot be made is a problem, never green. nil Evidence: this instance cannot check, and says nothing.
func (s *Service) evidenceFix(ctx context.Context, project string) *Fix {
	if s.Evidence == nil {
		return nil
	}
	text, err := s.Evidence(ctx, project)
	if err == nil && text == "" {
		return nil
	}
	if err != nil {
		text = "Whether the project declares the evidence its tester's pass rests on could not be read now. Open the project's settings to see."
	}
	return &Fix{Text: text, Field: "Project → Settings → Evidence", Href: "/projects/" + project + "/settings#evidence_kind", Shared: true}
}

// deputyFix is the problem of the deputy-owner having no real provider (wfbind.DeputyGap), which the Done check of every project needs; nil when there is none. A check that cannot be made is a problem, never green.
// nil Deputy: this instance cannot check, and says nothing.
func (s *Service) deputyFix(ctx context.Context) *Fix {
	if s.Deputy == nil {
		return nil
	}
	text, err := s.Deputy(ctx)
	if err == nil && text == "" {
		return nil
	}
	if err != nil {
		text = "Whether the deputy-owner has a real provider could not be read now. Open its Settings tab to see."
	}
	return &Fix{Text: text, Field: "Agents → deputy-owner → Config → Provider", Href: "/agents/deputy-owner/config", Shared: true}
}

// goalsFix is the problem of a project with no goals written (wfbind.GoalsGap, the one check the turn-on uses too); nil when it has some. A check that cannot be made is a problem, never green.
// nil Goals: this instance cannot check, and says nothing.
func (s *Service) goalsFix(ctx context.Context, project string) *Fix {
	if s.Goals == nil {
		return nil
	}
	text, err := s.Goals(ctx, project)
	if err == nil && text == "" {
		return nil
	}
	if err != nil {
		text = "Whether the project has goals written could not be read now. Open the project's settings to see."
	}
	return &Fix{Text: text, Field: "Project → Settings → Goals", Href: "/projects/" + project + "/settings#goals", Shared: true}
}

// folderFix is the problem of a project whose memory or vault folder is not made (its creation stopped part way), once for every page that judges readiness; nil when the folder is
// complete. A folder that cannot be read is a problem too, never green.
func (s *Service) folderFix(ctx context.Context, r integrations.EnvironmentRepo, project string) *Fix {
	incomplete, err := r.FolderIncomplete(ctx, project)
	if err == nil && !incomplete {
		return nil
	}
	text := "Finish creating the project's memory and vault folder: press Retry below."
	if err != nil {
		text = "Whether the project's memory and vault folder is made could not be read now. Open the project to see."
	}
	return &Fix{Text: text, Field: "Project → Creation → Retry", Href: "/projects/" + project + "#creation"}
}

// imageFacts reads what the installed harnesses need and what an image was found to hold once for all the steps of a page (every step of a project runs in its one image).
type imageFacts struct {
	r         integrations.EnvironmentRepo
	project   string
	build     *environment.ImageBuild // the latest build that bears on the image: failed (its cause is the finding) or running (the image is on its way)
	buildRead bool
	needs     []string
	needsErr  bool // what the harnesses need could not be read: an error never reads as green
	read      bool
	checks    map[string]*environment.ImageCheck
}

func (f *imageFacts) findings(ctx context.Context, image string) []environment.Finding {
	if !f.read {
		f.needs, f.checks = nil, map[string]*environment.ImageCheck{}
		n, err := f.r.ImageNeeds(ctx)
		f.needs, f.needsErr, f.read = n, err != nil, true
	}
	if f.needsErr {
		return []environment.Finding{{Code: environment.ProblemImage, Text: "what the agents' programs need in the image could not be read now, so the image cannot be judged. Try again"}}
	}
	digest := environment.ImageDigestOf(image)
	c, ok := f.checks[digest]
	if !ok && digest != "" {
		c, _ = f.r.ImageCheck(ctx, digest) // a check that cannot be read is "not checked": the page never says No problems on it
		f.checks[digest] = c
	}
	if missing, _ := c.Lacks(f.needs); len(missing) > 0 { // the image lacks programs: when its build FAILED, that is the finding, said once, and the missing programs are its symptoms;
		if !f.buildRead { // when a build is RUNNING, the image is on its way and "pin or build one" is not the advice
			f.build, _ = f.r.ImageBuild(ctx, f.project) // a build that cannot be read leaves the symptoms, which are true
			f.buildRead = true
		}
		switch {
		case f.build != nil && f.build.Status == environment.BuildFailed:
			return []environment.Finding{{Code: environment.ProblemImageBuild, Text: f.build.Words()}}
		case f.build != nil && f.build.Status == environment.BuildRunning:
			return []environment.Finding{{Code: environment.ProblemImageBuilding, Text: "the image is being built (build " + strconv.FormatInt(f.build.ID, 10) + "): the one the project holds now lacks " + strings.Join(missing, ", ") +
				", which the agents' programs need, so a run waits for the build. It takes the new image when the build ends; see the Image page's Builds"}}
		}
	}
	return environment.ImageFindings(image, c, f.needs)
}

// honest are the problems a plan has that Compose does not judge, so that "No problems" is never said while a run would fail: the image (none pinned, not checked, lacking what the
// agents' programs need) and each skill that no skill source holds. A run is refused on none of the image's but a missing need (pkg/ready); these are the page's.
func (s *Service) honest(ctx context.Context, img *imageFacts, project string, n environment.WorkflowNode, p environment.RunPlan) []Fix {
	var out []Fix
	for _, f := range img.findings(ctx, p.Image) {
		fix := Fix{Text: sentence(f.Text), Field: "Container → Image → Check", Href: ImageHref(project)}
		if f.Code == environment.ProblemImageBuild {
			fix.Field, fix.Retry, fix.Shared = "Container → Image → Builds", ImageHref(project)+"/retry", true
		}
		out = append(out, fix)
	}
	return append(out, s.skillFixes(ctx, project, "/agents/"+n.Agent+"/config#skills", p.Skills)...)
}

// skillFixes is one problem for each skill of a plan that no skill source gives. This is the one place that says which skills are unknown: the pages link a skill only when
// it has no entry here. roleHref is where the agent's own skills are fixed.
func (s *Service) skillFixes(ctx context.Context, project, roleHref string, skills []environment.SkillUse) []Fix {
	var out []Fix
	if s.SkillSources == nil {
		return out
	}
	for _, k := range skills {
		if _, err := s.SkillSources.Resolve(ctx, []string{k.Name}); err != nil {
			x := Fix{Text: sentence(refusalText(err)), Field: "Container → Skills", Href: ContainerHref(project) + "#env-skills", Skill: k.Name}
			if k.Why == environment.WhyRole {
				x.Field, x.Href = "the agent's Settings → Skills", roleHref
			}
			out = append(out, x)
		}
	}
	return out
}

func refusalText(err error) string {
	var rf contract.Refusal
	if errors.As(err, &rf) {
		return rf.Text
	}
	return "The skill cannot be read now"
}

// noPlanWords is what a page says when a step's plan cannot be made. The cause (a database error) is never shown on a page.
const noPlanWords = "No plan for this step: its agent or the environment version it needs cannot be found."

// RunPlan is the plan recorded on run, for the run page.
func (s *Service) RunPlan(ctx context.Context, run int64) (RunView, error) {
	rec, err := s.UoW.Read().Environments().Recorded(ctx, run)
	if err != nil {
		return RunView{}, err
	}
	v := RunView{Run: run, Project: rec.Project, EnvVersion: rec.EnvVersion, Recorded: rec.Plan != nil, Ended: rec.Ended, LogDeleted: rec.LogDeleted}
	if rec.Plan != nil {
		v.Plan, v.Fixes = *rec.Plan, Fixes(rec.Project, *rec.Plan)
		for _, f := range s.skillFixes(ctx, rec.Project, "", rec.Plan.Skills) {
			v.Unknown = append(v.Unknown, f.Skill)
		}
	}
	if v.Received = rec.Received; rec.Received != nil && rec.Plan != nil {
		v.Mismatches = environment.Compare(*rec.Plan, *rec.Received)
	}
	return v, nil
}

// Fixes are the plan's problems, each with the field of the project's tab (or the Image page) that fixes it.
func Fixes(project string, p environment.RunPlan) []Fix {
	container, secrets := DefaultsHref(""), DefaultsHref("")
	if project != "" {
		container, secrets = ContainerHref(project), SecretsHref(project)
	}
	var out []Fix
	for _, f := range p.Problems {
		x := Fix{Text: sentence(f.Text)}
		switch f.Code {
		case environment.ProblemSlot:
			if f.Name == environment.TargetSlot && project != "" {
				x.Field, x.Href = "Targets", svc.TargetsHref(project)
			} else {
				x.Field, x.Href = "Container → Tool servers → "+f.Name, container+"#env-slots"
			}
		case environment.ProblemStdio:
			x.Field, x.Href = "Container → Image (build it with "+f.Name+", or pin one that carries it)", ImageHref(project)
		case environment.ProblemFiles:
			x.Field, x.Href = "Secrets → Secret files", secrets+"#env-secrets"
		default:
			x.Field, x.Href = "Container", container
		}
		out = append(out, x)
	}
	return out
}

// sentence is a plan's finding as a sentence: a capital first, a full stop last.
func sentence(s string) string {
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// SkillHref is the page of a skill that exists: its source's page of it. A skill that no source gives has no page: skillFixes says which, and the page does not call this for them.
func SkillHref(name string) string {
	source, skill, err := integrations.ParseSkillName(name)
	if err != nil {
		return "/integrations/skills"
	}
	return "/integrations/skills/" + source + "/" + skill
}
