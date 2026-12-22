package environment_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

var bg = context.Background()

// skillStore is the skills store of this box as the skill sources service sees it: local and team each have the skills listed here.
type skillStore struct{ skills map[string][]string }

func (s skillStore) LocalHead(context.Context) (string, error) { return "aaaabbbbccccdddd", nil }
func (s skillStore) Mirror(context.Context, string, string, string, string) (string, error) {
	return "", errors.New("no network")
}
func (s skillStore) Probe(context.Context, string, string, string) (string, error) {
	return "", errors.New("no network")
}
func (s skillStore) Export(_ context.Context, source, _ string) (string, error) { return source, nil }
func (s skillStore) Skills(dir string) []integrations.Skill {
	var out []integrations.Skill
	for _, n := range s.skills[dir] {
		out = append(out, integrations.Skill{Name: n, Description: "the " + n + " skill"})
	}
	return out
}
func (s skillStore) Read(string, string) (string, error) { return "", nil }
func (s skillStore) Drop(string) error                   { return nil }

type fixture struct {
	t                          *testing.T
	st                         *memfake.Store
	s                          *envsvc.Service
	site, other, memory        integrations.ToolServer
	browser                    integrations.ToolServer // started inside the run
	ownFile, shared, theirFile integrations.Credential
}

func code(err error) int {
	var r contract.Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return 0
}

func declare(t *testing.T, st *memfake.Store, n integrations.NewCredential) integrations.Credential {
	t.Helper()
	var c integrations.Credential
	if err := st.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		rows, err := r.Credentials().Declare(ctx, 1, n.Rows())
		if err == nil {
			c = rows[0]
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return c
}

// newFixture is project demo, whose workflow asks for target (n3, n8) and playwright (n8), with a global HTTP server, a stdio browser, project other's own server and the
// memory every run gets; secret files of demo, shared and of other; the skill sources local (greet, review) and team (greet, audit).
func newFixture(t *testing.T) *fixture {
	st := memfake.New(1)
	st.PutSetting("egress_never_hosts", `["www.real-site.example"]`)
	demo, other := st.PutProject("demo"), st.PutProject("other")
	st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target", "project_memory"}},
		{ID: "n8", Name: "Build", Agent: "engineer", Mode: "rw", Slots: []string{"target", "playwright"}}})
	st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m", Skills: []string{"review"}})
	st.PutImageCheck("sha256:test", &environment.ImageCheck{}) // the environment's image was checked (a plan counts the check; plans_honest_test.go sets it otherwise)
	f := &fixture{t: t, st: st}
	f.site = st.PutServer(integrations.ToolServer{Name: "site", Transport: integrations.TransportHTTP, URL: "http://site.test/mcp"})
	if err := st.Do(bg, func(ctx context.Context, r integrations.Repos) error { // the project's target answers the slot target
		_, err := r.Targets().Add(ctx, "demo", "site", true, f.site.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.browser = st.PutServer(integrations.ToolServer{Name: "browser", Transport: integrations.TransportStdio, Command: []string{"npx", "browser"}})
	f.memory = st.PutServer(integrations.ToolServer{Name: "project_memory", Transport: integrations.TransportHTTP, URL: "http://mem.test/mcp", AllRuns: true})
	f.other = st.PutServer(integrations.ToolServer{Name: "theirs", Transport: integrations.TransportHTTP, URL: "http://theirs.test/mcp", Scope: other})
	f.ownFile = declare(t, st, integrations.NewCredential{Name: "admin-password", Scope: demo, Class: integrations.ClassFile, Fields: []string{"value"}, GlobalMount: "agent_orchestrator"})
	f.shared = declare(t, st, integrations.NewCredential{Name: "shared-key", Class: integrations.ClassFile, Fields: []string{"value"}, GlobalMount: "agent_orchestrator"})
	f.theirFile = declare(t, st, integrations.NewCredential{Name: "their-key", Scope: other, Class: integrations.ClassFile, Fields: []string{"value"}, GlobalMount: "agent_orchestrator"})
	if err := st.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		src, err := r.SkillSources().Add(ctx, 1, integrations.SkillSource{Name: "team", Kind: integrations.SkillSourceGit, URL: "https://git.example.test/team.git", Ref: "main"})
		if err != nil {
			return err
		}
		return r.SkillSources().RecordFetch(ctx, src.ID, "eeeeffff00001111", integrations.Check{OK: true})
	}); err != nil {
		t.Fatal(err)
	}
	creds := &svc.Credentials{UoW: st}
	f.s = &envsvc.Service{UoW: st, Credentials: creds, ToolServers: &svc.ToolServers{UoW: st},
		SkillSources: &svc.SkillSources{UoW: st, Store: skillStore{map[string][]string{"local": {"greet", "review"}, "team": {"greet", "audit"}}}, Credentials: creds},
		Pin: func(_ context.Context, ref string) (environment.Pin, error) {
			if ref == "localhost/missing" {
				return environment.Pin{}, errors.New("no such image on this box")
			}
			return environment.Pin{Ref: ref, Digest: "sha256:" + ref, Tools: []string{"browser"}}, nil
		}}
	return f
}

var demo = envsvc.Ref{Project: "demo"}

// Find with System names the environment of the project of kind system, whatever else the ref says; with no system project it is a refusal, and an ordinary ref is not changed by it.
func TestFindTheSystemProjectsEnvironment(t *testing.T) {
	f := newFixture(t)
	if _, err := f.s.Find(bg, envsvc.Ref{System: true}); code(err) != 404 {
		t.Fatalf("no system project: %v", err)
	}
	f.st.PutSystem("ao")
	got, err := f.s.Find(bg, envsvc.Ref{System: true})
	if err != nil || got.Project != "ao" || got.ProjectKind != environment.SystemProject {
		t.Fatalf("the system ref: %+v %v", got, err)
	}
	if got, err = f.s.Find(bg, envsvc.Ref{System: true, Project: "demo", Name: "demo"}); err != nil || got.Project != "ao" {
		t.Fatalf("the system ref beside a project: %+v %v", got, err)
	}
	if got, err = f.s.Find(bg, demo); err != nil || got.Project != "demo" || got.ProjectKind == environment.SystemProject {
		t.Fatalf("an ordinary ref: %+v %v", got, err)
	}
}

// input is the form as it opens: every field as the current version holds it.
func (f *fixture) input() envsvc.Input {
	f.t.Helper()
	c, err := f.s.Find(bg, demo)
	if err != nil {
		f.t.Fatal(err)
	}
	in := envsvc.Input{Base: c.Version, Limits: c.Limits, Browser: c.Browser, Dangerous: c.Dangerous, Note: c.Note, Egress: environment.EgressText(c.Egress), Files: c.Files,
		Extra: c.Extra, Skills: c.Skills, Slots: map[string]string{}}
	for slot, a := range c.Slots {
		in.Slots[slot] = envsvc.NoneChoice
		if a.Server > 0 {
			in.Slots[slot] = map[int64]string{f.site.ID: "site", f.browser.ID: "browser"}[a.Server]
		}
	}
	return in
}

func (f *fixture) save(in envsvc.Input) (int, error) { return f.s.Save(bg, 1, demo, in) }

func history(t *testing.T, st *memfake.Store) []string {
	es, _ := st.Read().History().Recent(bg, 50)
	var out []string
	for _, e := range es {
		out = append(out, e.Summary)
	}
	return out
}

// One Save is one new version with a history row per section it changes; saving the same form again writes nothing.
func TestASaveIsOneVersionWithARowPerChangedSection(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Egress = "files.example.org rw\n.mirror.example.org both"
	in.Limits.Memory, in.Skills = "1g", []string{"greet", "team/audit"}
	in.Slots = map[string]string{"playwright": envsvc.NoneChoice}
	in.Files = []environment.FileUse{{Secret: f.ownFile.ID, File: "admin-password"}}
	v, err := f.save(in)
	if err != nil || v != in.Base+1 {
		t.Fatalf("save: %d %v", v, err)
	}
	c, _ := f.s.Find(bg, demo)
	if c.Version != v || c.Limits.Memory != "1g" || len(c.Egress) != 2 || !slices.Equal(c.Skills, in.Skills) || c.Slots["target"].Server != 0 || !c.Slots["playwright"].None || len(c.Files) != 1 {
		t.Fatalf("saved %+v", c)
	}
	h := history(t, f.st)
	if len(h) != 5 { // network, tools, skills, secret files, limits
		t.Fatalf("history rows %d: %q", len(h), h)
	}
	for _, row := range h {
		if !strings.HasPrefix(row, "demo environment v"+strconv.Itoa(v)+": ") {
			t.Fatalf("row %q", row)
		}
	}
	again := f.input()
	if v2, err := f.save(again); err != nil || v2 != v || len(history(t, f.st)) != 5 {
		t.Fatalf("an unchanged form wrote: %d %v", v2, err)
	}
}

// A form opened on an older version is refused in words and changes nothing.
func TestAFormOnAnOlderVersionIsRefused(t *testing.T) {
	f := newFixture(t)
	old := f.input()
	in := f.input()
	in.Limits.Memory = "1g"
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	old.Limits.Memory = "4g"
	_, err := f.save(old)
	if code(err) != 409 || !strings.Contains(err.Error(), "saved meanwhile") {
		t.Fatalf("stale save: %v", err)
	}
	if c, _ := f.s.Find(bg, demo); c.Limits.Memory != "1g" {
		t.Fatalf("the refused save changed memory to %s", c.Limits.Memory)
	}
}

// A slot is answered with a server the project may use or with None; a slot no node asks for, another project's server, one given by a rule of its own, and one that does
// not exist are refused; a slot answered but asked by no node any more is removed by an empty answer.
func TestSlotAnswersAreHeldToThePicker(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct {
		slot, server string
		code         int
	}{{"playwright", "theirs", 422}, {"playwright", "project_memory", 422}, {"playwright", "nope", 404}, {"unasked", "site", 422}, {"Bad Slot", "site", 422}} {
		in := f.input()
		in.Slots = map[string]string{c.slot: c.server}
		if _, err := f.save(in); code(err) != c.code {
			t.Fatalf("%s=%s: want %d, got %v", c.slot, c.server, c.code, err)
		}
	}
	foreign := f.st.PutServer(integrations.ToolServer{Name: "foreign", Transport: integrations.TransportHTTP, URL: "http://foreign.test/mcp", Auth: integrations.ToolAuth{Kind: integrations.SignInToken, Cred: f.theirFile.Name}})
	in := f.input()
	in.Slots = map[string]string{"playwright": foreign.Name}
	if _, err := f.save(in); code(err) != 422 || !strings.Contains(err.Error(), "belongs to project") {
		t.Fatalf("a server signing in with another project's credential: %v", err)
	}
	in = f.input()
	in.Slots = map[string]string{"target": "theirs", "playwright": "browser"} // the answer for target is not read: no refusal for a server the project may not use
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	form, err := f.s.Form(bg, demo)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]envsvc.SlotRow{}
	for _, r := range form.Slots {
		rows[r.Slot] = r
	}
	if !rows["target"].Targets || rows["target"].Answer != envsvc.TargetsAnswer || len(rows["target"].AskedBy) != 2 || rows["playwright"].Warn == "" || !strings.Contains(rows["playwright"].Warn, "does not carry browser") {
		t.Fatalf("slot rows %+v", form.Slots)
	}
	f.st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Agent: "architect", Mode: "ro", Slots: []string{"target"}}})
	form, _ = f.s.Form(bg, demo)
	if len(form.Slots) != 2 || !form.Slots[0].LeftOver || form.Slots[0].Slot != "playwright" {
		t.Fatalf("the slot no node asks for is not shown as left over: %+v", form.Slots)
	}
	in = f.input()
	in.Slots["playwright"] = ""
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.s.Find(bg, demo); len(c.Slots) != 0 {
		t.Fatalf("the left-over slot was not removed: %+v", c.Slots)
	}
}

// Two picked skills with one name are refused (one folder per name under /skills), and so is a skill its source does not have; a held one stays.
func TestSkillsAreRefusedOnANameClashOrWhenMissing(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Skills = []string{"greet", "team/greet"}
	if _, err := f.save(in); code(err) != 422 || !strings.Contains(err.Error(), "one name") {
		t.Fatalf("a name clash: %v", err)
	}
	in.Skills = []string{"team/nope"}
	if _, err := f.save(in); code(err) != 422 {
		t.Fatalf("a missing skill: %v", err)
	}
	in.Skills = []string{"review", "team/audit"}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
}

// The pickers offer only what this project may use: the global servers and its own (never another project's, never one every run gets), secret files of the project and
// shared ones, and the skills of the registered sources; the agents of the workflow are shown with their harness and role skills.
func TestThePickersOfferOnlyWhatTheProjectMayUse(t *testing.T) {
	f := newFixture(t)
	form, err := f.s.Form(bg, demo)
	if err != nil {
		t.Fatal(err)
	}
	var servers, files, skills []string
	for _, x := range form.Extra {
		servers = append(servers, x.Name)
	}
	for _, x := range form.Files {
		files = append(files, x.Name)
	}
	for _, x := range form.Skills {
		skills = append(skills, x.Name)
	}
	if !slices.Equal(servers, []string{"browser", "site"}) || !slices.Equal(form.Always, []string{"project_memory"}) {
		t.Fatalf("servers offered %q, always %q", servers, form.Always)
	}
	if slices.Contains(files, "their-key") || !slices.Contains(files, "admin-password") || !slices.Contains(files, "shared-key") {
		t.Fatalf("files offered %q", files)
	}
	if !slices.Equal(skills, []string{"greet", "review", "team/greet", "team/audit"}) {
		t.Fatalf("skills offered %q", skills)
	}
	if len(form.Agents) != 1 || form.Agents[0].Name != "architect" || form.Agents[0].Harness != "fake" || !slices.Equal(form.Agents[0].Nodes, []string{"Write scope"}) {
		t.Fatalf("agents %+v", form.Agents)
	}
	in := f.input()
	in.Extra = []int64{f.other.ID}
	if _, err := f.save(in); code(err) != 422 {
		t.Fatalf("another project's server ticked: %v", err)
	}
	in = f.input()
	in.Files = []environment.FileUse{{Secret: f.theirFile.ID, File: "x"}}
	if _, err := f.save(in); code(err) != 422 {
		t.Fatalf("another project's secret file: %v", err)
	}
}

// A project's image is changed on its Image page only (PinImage); the template's is pinned on its form; an image not on this box is refused and nothing is saved.
func TestAnImageIsPinnedWhereItBelongs(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Image = "localhost/other"
	if _, err := f.save(in); code(err) != 422 {
		t.Fatalf("a project's form changed the image: %v", err)
	}
	if _, err := f.s.PinImage(bg, 1, "demo", "localhost/missing"); code(err) != 422 {
		t.Fatalf("a missing image: %v", err)
	}
	v, err := f.s.PinImage(bg, 1, "demo", "localhost/tools")
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := f.s.Find(bg, demo); c.Version != v || c.Image.Digest != "sha256:localhost/tools" || !slices.Equal(c.Image.Carried, []string{"browser"}) {
		t.Fatalf("pinned %+v", c.Image)
	}
	f.st.PutEnv("template", "", nil)
	tpl := envsvc.Ref{Name: "template"}
	c, _ := f.s.Find(bg, tpl)
	if envsvc.Home(c) != "/integrations/defaults" {
		t.Fatalf("the template's home %s", envsvc.Home(c))
	}
	form := envsvc.Input{Base: c.Version, Limits: c.Limits, Egress: "", Image: "localhost/next"}
	if _, err := f.s.Save(bg, 1, tpl, form); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.s.Find(bg, tpl); c.Image.Ref != "localhost/next" {
		t.Fatalf("the template's pin: %+v", c.Image)
	}
	form.Base, form.Slots = c.Version+1, map[string]string{"playwright": "site"}
	if _, err := f.s.Save(bg, 1, tpl, form); code(err) != 422 {
		t.Fatalf("the template answered a slot: %v", err)
	}
}

// A tab saves its own part as a new version and keeps every other part as it is, whatever the form holds of them; the tab's own rules still hold.
func TestAPartSavesOnlyItsOwnFieldsAndKeepsTheRest(t *testing.T) {
	f := newFixture(t)
	in := f.input()
	in.Egress, in.Limits.Memory, in.Skills = "files.example.org rw", "1g", []string{"greet"}
	in.Files = []environment.FileUse{{Secret: f.ownFile.ID, File: "admin-password"}}
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		part envsvc.Part
		edit func(*envsvc.Input)
		want func(environment.Current) bool
	}{
		{envsvc.PartWebsites, func(in *envsvc.Input) { in.Egress = "other.example.org ro" }, func(c environment.Current) bool {
			return len(c.Egress) == 1 && c.Egress[0].Host == "other.example.org" && c.Limits.Memory == "1g" && len(c.Files) == 1 && len(c.Skills) == 1
		}},
		{envsvc.PartContainer, func(in *envsvc.Input) { in.Limits.Memory, in.Skills, in.Egress, in.Files = "2g", nil, "", nil }, func(c environment.Current) bool {
			return c.Limits.Memory == "2g" && len(c.Skills) == 0 && len(c.Egress) == 1 && len(c.Files) == 1
		}},
		{envsvc.PartSecrets, func(in *envsvc.Input) { in.Files, in.Limits.Memory, in.Egress = nil, "4g", "" }, func(c environment.Current) bool {
			return len(c.Files) == 0 && c.Limits.Memory == "2g" && len(c.Egress) == 1
		}},
	} {
		in := f.input()
		c.edit(&in)
		v, err := f.s.SavePart(bg, 1, demo, c.part, in)
		if err != nil {
			t.Fatalf("part %d: %v", c.part, err)
		}
		if cur, _ := f.s.Find(bg, demo); cur.Version != v || !c.want(cur) {
			t.Fatalf("part %d saved %+v", c.part, cur)
		}
	}
	in = f.input()
	in.Egress = "real.example.org rw" // the Websites tab holds the never list; the Container tab does not read this field at all
	f.st.PutSetting("egress_never_hosts", `["real.example.org"]`)
	if _, err := f.s.SavePart(bg, 1, demo, envsvc.PartWebsites, in); code(err) != 422 {
		t.Fatalf("a never-list host on the websites tab: %v", err)
	}
	if _, err := f.s.SavePart(bg, 1, demo, envsvc.PartContainer, in); err != nil {
		t.Fatalf("the container tab does not read the egress field: %v", err)
	}
}

// "This project works on no target" is the one answer of the slot target the environment keeps: the Targets tab sets it as a new version, a save of a tab keeps it, and clearing it takes it
// off. Setting what is already set writes nothing.
func TestTheNoTargetChoiceIsOneVersionAndKeptByASave(t *testing.T) {
	f := newFixture(t)
	c0, _ := f.s.Find(bg, demo)
	v, err := f.s.SetNoTarget(bg, 1, demo, true)
	if err != nil || v != c0.Version+1 {
		t.Fatalf("set: %d %v", v, err)
	}
	if c, _ := f.s.Find(bg, demo); !c.Slots["target"].None {
		t.Fatalf("not stored: %+v", c.Slots)
	}
	if v2, err := f.s.SetNoTarget(bg, 1, demo, true); err != nil || v2 != v {
		t.Fatalf("setting it again wrote a version: %d %v", v2, err)
	}
	in := f.input()
	in.Base = v
	in.Limits.Memory = "3g"
	if _, err := f.save(in); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.s.Find(bg, demo); !c.Slots["target"].None {
		t.Fatalf("a save dropped it: %+v", c.Slots)
	}
	if got := history(t, f.st); !strings.Contains(strings.Join(got, "|"), "target") {
		t.Fatalf("no history row says it: %v", got)
	}
	cur, _ := f.s.Find(bg, demo)
	if _, err := f.s.SetNoTarget(bg, 1, demo, false); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.s.Find(bg, demo); c.Version != cur.Version+1 || c.Slots["target"].None {
		t.Fatalf("not cleared: %+v", c)
	}
}
