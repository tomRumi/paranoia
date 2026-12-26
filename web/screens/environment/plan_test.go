package environment

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

// The plan page has one block per step, problems first with a link to the field that fixes them, then where the run runs, its tools, skills and credentials; the form links to it.
func TestThePlanPageShowsEachStepProblemsFirst(t *testing.T) {
	s := newSite(t)
	f := s.form(t)
	f.Set("egress", "docs.example.org both\nci.example.org rw")
	if code, body, _ := s.do(t, "owner", "POST", "/projects/demo/websites", f); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	code, page, _ := s.do(t, "member", "GET", "/projects/demo/environment/plan", nil)
	if code != 200 {
		t.Fatalf("GET: %d %s", code, page)
	}
	for _, want := range []string{`id="node-n3"`, `id="node-n8"`, `id="plan-problems"`, `data-plan-egress`, `data-plan-tools`, `data-plan-skills`, `data-plan-files`, `href="/agents/architect/config"`,
		`harness <span class="font-monospace">fake 1</span>`, `href="/projects/demo/targets"`, `href="/projects/demo/workflow"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the plan page lacks %s", want)
		}
	}
	n3 := page[strings.Index(page, `id="node-n3"`):strings.Index(page, `id="node-n8"`)]
	if p, w := strings.Index(n3, "data-plan-problem"), strings.Index(n3, "data-plan-where"); p < 0 || p > w {
		t.Errorf("n3's unanswered slot is not listed first in its block:\n%s", n3)
	}
	if !strings.Contains(n3, `data-plan-host="docs.example.org"`) || strings.Contains(n3, "ci.example.org") { // n3 is read-only: the read-write host is not its
		t.Errorf("the network block lists each host for the runs of its mode:\n%s", n3)
	}
	if !strings.Contains(page, "The never list (Settings)") {
		t.Error("the network block does not say the never list is held on top")
	}
	if strings.Contains(page, `id="node-n4"`) || strings.Contains(page, "pgx") || strings.Contains(page, "no rows") {
		t.Error("an owner gate has no plan block, and no database error is shown on a page")
	}
	if _, form, _ := s.do(t, "owner", "GET", "/projects/demo/container", nil); !strings.Contains(form, `href="/projects/demo/environment/plan"`) {
		t.Error("the Container tab does not link the plan page")
	}
	if code, _, _ := s.do(t, "owner", "GET", "/projects/nope/environment/plan", nil); code != 404 {
		t.Errorf("a project that is not there: %d", code)
	}
}

// The run page's section shows the recorded plan; a run from before plans were recorded is said to be one, never shown as a run with no tools.
func TestTheRunSectionSaysARunFromBeforePlans(t *testing.T) {
	s := newSite(t)
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	p := environment.RunPlan{Mode: "rw", EnvVersion: 5, Image: "localhost/x@sha256:1", Tools: []environment.ToolUse{{Name: "site", Kind: "http", Why: environment.WhyEnv}}}
	s.st.PutRecorded(7, environment.Recorded{Plan: &p, EnvVersion: 5, Project: "demo"})
	s.st.PutRecorded(6, environment.Recorded{EnvVersion: 2, Project: "demo"})
	got, err := scr.runSection(context.Background(), nil, "7")
	if err != nil || !strings.Contains(string(got), `data-plan-tool="site"`) || !strings.Contains(string(got), "environment version 5") || strings.Contains(string(got), "before plans") {
		t.Fatalf("a recorded plan: %v\n%s", err, got)
	}
	got, err = scr.runSection(context.Background(), nil, "6")
	if err != nil || !strings.Contains(string(got), "This run started before plans were recorded (environment version 2); its grant was built when it opened.") ||
		strings.Contains(string(got), "No tool server") {
		t.Fatalf("a run from before plans: %v\n%s", err, got)
	}
}

// A run whose session was deleted has no plan any more: the section draws nothing, not "started before plans".
func TestTheRunSectionIsLeftOutOfADeletedRun(t *testing.T) {
	s := newSite(t)
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	s.st.PutRecorded(6, environment.Recorded{EnvVersion: 2, Project: "demo", LogDeleted: true})
	if got, err := scr.runSection(context.Background(), nil, "6"); err != nil || got != "" {
		t.Fatalf("a deleted run: %v\n%s", err, got)
	}
}

// The run section shows what the run received beside the plan: the launcher's half, the harness's (with its source), and either "Matches the plan" or each difference in words.
func TestTheRunSectionShowsWhatTheRunReceived(t *testing.T) {
	s := newSite(t)
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	p := environment.RunPlan{Mode: "rw", Image: "localhost/x@sha256:1", Skills: []environment.SkillUse{{Name: "acc-greet"}}}
	l := environment.Launched{Image: "localhost/x@sha256:1", Skills: []string{"acc-greet"}}
	s.st.PutRecorded(8, environment.Recorded{Plan: &p, Project: "demo", Received: &environment.Received{Source: "fake: as seen in the container", Skills: []string{"acc-greet"}, Launcher: l}})
	s.st.PutRecorded(9, environment.Recorded{Plan: &p, Project: "demo", Received: &environment.Received{Source: "fake: as seen in the container", Launcher: l}})
	s.st.PutRecorded(10, environment.Recorded{Plan: &p, Project: "demo"})
	got, err := scr.runSection(context.Background(), nil, "8")
	if err != nil || !strings.Contains(string(got), "fake: as seen in the container") || !strings.Contains(string(got), `id="run-matches"`) || strings.Contains(string(got), "data-received-diff") {
		t.Fatalf("a run that received its plan: %v\n%s", err, got)
	}
	got, _ = scr.runSection(context.Background(), nil, "9")
	if !strings.Contains(string(got), "Planned and not received: skill acc-greet.") || strings.Contains(string(got), `id="run-matches"`) {
		t.Fatalf("a skill not received:\n%s", got)
	}
	got, _ = scr.runSection(context.Background(), nil, "10")
	if !strings.Contains(string(got), `id="run-received-none"`) {
		t.Fatalf("nothing received:\n%s", got)
	}
	// claude leaves a skill whose SKILL.md says user-invocable: false out of its init event: the launcher read that (Hidden), so it is no difference, and the page says why
	h := l
	h.Hidden = []string{"acc-greet"}
	s.st.PutRecorded(11, environment.Recorded{Plan: &p, Project: "demo", Received: &environment.Received{Source: "claude: its own init event", Launcher: h}})
	got, _ = scr.runSection(context.Background(), nil, "11")
	if !strings.Contains(string(got), `id="run-matches"`) || !strings.Contains(string(got), `id="run-received-unlisted"`) || !strings.Contains(string(got), "user-invocable: false") {
		t.Fatalf("a hidden skill the harness did not list:\n%s", got)
	}
}

// An ended run never says "not reported yet": a harness half that is unreadable or names no source is a difference with its reason, and no half at all is "did not report". Only a
// run still going says it is waiting.
func TestTheRunSectionSaysWhyAHarnessHalfIsMissingOrUnusable(t *testing.T) {
	s := newSite(t)
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	p := environment.RunPlan{Mode: "rw", Image: "localhost/x@sha256:1"}
	l := environment.Launched{Image: "localhost/x@sha256:1"}
	for i, raw := range []string{`[1,2]`, `{"skills":"a"}`, `{"skills":["evil"],"tools":["x"]}`, `{"source":"\u0001","skills":["evil"]}`} {
		_, why := environment.CleanReceived([]byte(raw))
		s.st.PutRecorded(int64(20+i), environment.Recorded{Plan: &p, Project: "demo", Ended: true, Received: &environment.Received{Invalid: why, Launcher: l}})
		got, _ := scr.runSection(context.Background(), nil, strconv.Itoa(20+i))
		if !strings.Contains(string(got), "its report cannot be used: "+why) || strings.Contains(string(got), "not reported yet") || strings.Contains(string(got), `id="run-matches"`) || strings.Contains(string(got), "evil") {
			t.Errorf("%s:\n%s", raw, got)
		}
	}
	s.st.PutRecorded(30, environment.Recorded{Plan: &p, Project: "demo", Ended: true, Received: &environment.Received{Launcher: l}})
	s.st.PutRecorded(31, environment.Recorded{Plan: &p, Project: "demo", Received: &environment.Received{Launcher: l}})
	got, _ := scr.runSection(context.Background(), nil, "30")
	if !strings.Contains(string(got), "The harness did not report") || strings.Contains(string(got), "not reported yet") || strings.Contains(string(got), `id="run-matches"`) {
		t.Errorf("ended, no half:\n%s", got)
	}
	got, _ = scr.runSection(context.Background(), nil, "31")
	if !strings.Contains(string(got), `id="run-received-pending"`) || !strings.Contains(string(got), "so far") {
		t.Errorf("running, no half:\n%s", got)
	}
}

// skillShelf is a skills store that holds local/greet and nothing else.
type skillShelf struct{}

func (skillShelf) LocalHead(context.Context) (string, error) { return "aaaabbbbccccdddd", nil }
func (skillShelf) Mirror(context.Context, string, string, string, string) (string, error) {
	return "", nil
}
func (skillShelf) Probe(context.Context, string, string, string) (string, error) { return "", nil }
func (skillShelf) Export(_ context.Context, source, _ string) (string, error)    { return source, nil }
func (skillShelf) Skills(string) []integrations.Skill {
	return []integrations.Skill{{Name: "greet", Description: "greets"}}
}
func (skillShelf) Read(string, string) (string, error) { return "", nil }
func (skillShelf) Drop(string) error                   { return nil }

// A skill the product cannot find is plain text on the run page, never a link that answers 404; a skill it finds still links to its page.
func TestTheRunSectionNeverLinksASkillItCannotFind(t *testing.T) {
	s := newSite(t)
	s.env.SkillSources = &svc.SkillSources{UoW: s.st, Store: skillShelf{}, Credentials: &svc.Credentials{UoW: s.st}}
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	p := environment.RunPlan{Mode: "rw", Image: "localhost/x@sha256:1", Skills: []environment.SkillUse{{Name: "local/greet", Why: environment.WhyRole}, {Name: "no-such-source/no-such-skill", Why: environment.WhyRole}}}
	s.st.PutRecorded(20, environment.Recorded{Plan: &p, Project: "demo"})
	got, err := scr.runSection(context.Background(), nil, "20")
	if err != nil {
		t.Fatal(err)
	}
	page := string(got)
	if strings.Contains(page, `href="/integrations/skills/no-such-source/no-such-skill"`) {
		t.Errorf("a skill that does not exist is a dead link:\n%s", page)
	}
	if !strings.Contains(page, "no-such-source/no-such-skill") || !strings.Contains(page, "This skill cannot be found.") || strings.Contains(page, "see the problem above") {
		t.Errorf("the missing skill is not named with the run page's wording:\n%s", page)
	}
	if strings.Contains(page, `href="/agents"`) || strings.Contains(page, "data-plan-problem") {
		t.Errorf("the run section adds a problem or a fix link for a skill (the plan page owns it):\n%s", page)
	}
	if !strings.Contains(page, `href="/integrations/skills/local/greet"`) {
		t.Errorf("a skill that exists lost its link:\n%s", page)
	}
}

// The plan page keeps the per-agent problem for a skill no source gives, and its skill line points up at it.
func TestThePlanPageKeepsTheSkillProblemPerAgent(t *testing.T) {
	s := newSite(t)
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	p := environment.RunPlan{Skills: []environment.SkillUse{{Name: "no-such-source/no-such-skill", Why: environment.WhyRole}}}
	fix := envsvc.Fix{Text: "The skill cannot be given.", Field: "the agent's Config → Skills", Href: "/agents/architect/config#skills", Skill: "no-such-source/no-such-skill"}
	page := string(scr.body("plan_block", viewOf("demo", "architect", p, []envsvc.Fix{fix})))
	if !strings.Contains(page, `href="/agents/architect/config#skills"`) || !strings.Contains(page, "see the problem above") || strings.Contains(page, `href="/integrations/skills/no-such-source`) {
		t.Errorf("the plan page lost its per-agent skill problem:\n%s", page)
	}
}

// A step's block lists its targets with the access the run has, and every tool server, skill, website and secret says where it comes from (the step's slot, the agent, the project or every
// run), in Bootstrap tables with no Bootstrap grid.
func TestThePlanBlockNamesTargetsWithAccessAndWhereEachLineComesFrom(t *testing.T) {
	s := newSite(t)
	scr := newS(Deps{Env: s.env}, func(http.ResponseWriter, *http.Request, *core.User, int, core.Page) {})
	p := environment.RunPlan{Mode: "ro", Targets: []environment.TargetUse{{ID: 1, Name: "shop", Access: environment.AccessRO}, {ID: 2, Name: "blog", Access: environment.AccessRW}},
		Tools:  []environment.ToolUse{{Name: "shopmcp", Kind: "http", Why: environment.WhyTarget("shop", "n8")}, {Name: "notes", Kind: "http", Why: environment.WhyEveryRun}, {Name: "browser", Kind: "http", Why: environment.WhySlot("playwright", "n8")}},
		Skills: []environment.SkillUse{{Name: "local/greet", Why: environment.WhyRole}}}
	page := string(scr.body("plan_block", viewOf("demo", "engineer", p, nil)))
	for _, want := range []string{`data-plan-target="shop"`, `data-access="ro"`, `data-plan-target="blog"`, `data-access="rw"`, "step: slot target; project demo: target shop", "every run",
		"step: slot playwright; project demo", "agent engineer (role skill)"} {
		if !strings.Contains(page, want) {
			t.Errorf("the plan block lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, `class="row`) || strings.Contains(page, ` col-`) {
		t.Error("the plan block uses the Bootstrap grid")
	}
}
