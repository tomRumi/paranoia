package agents_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/pkg/service/agents/memfake"
)

const actor = contract.ActorID(7)

func fixture(t *testing.T) (*agents.Service, *memfake.Store) {
	t.Helper()
	m := memfake.New()
	m.AddProvider("anthropic", "anthropic_oauth", true, "opus", "sonnet")
	m.AddProvider("router", "bearer", true, "gpt", "sonnet-r")
	m.AddProvider("off", "bearer", false, "x")
	m.AddHarness("claude", true, "anthropic_oauth", "anthropic_key")
	m.AddHarness("pi", true, "bearer", "none")
	m.AddHarness("raw", false, "bearer")
	m.AddAgent("engineer", "anthropic", "opus", "claude", "Build it.")
	m.AddProject("shop")
	return &agents.Service{UoW: m}, m
}

func cfg() agents.Config {
	return agents.Config{Provider: "anthropic", Model: "opus", Effort: "medium", Harness: "claude"}
}

func refused(t *testing.T, err error, code int, words string) {
	t.Helper()
	var rf contract.Refusal
	if !errors.As(err, &rf) || rf.Code != code || !strings.Contains(rf.Text, words) {
		t.Fatalf("want a %d refusal with %q, got %v", code, words, err)
	}
}

func TestInstructionsSaveAsNextVersionWithHistory(t *testing.T) {
	s, m := fixture(t)
	n, err := s.SaveInstructions(context.Background(), actor, "engineer", "  Build it well.\r\nTest first.  ")
	if err != nil || n != 2 {
		t.Fatalf("version %d, %v", n, err)
	}
	vs := m.Versions("engineer")
	if len(vs) != 2 || vs[1].Instructions != "Build it well.\nTest first." || vs[1].Note != agents.SetupNote {
		t.Fatalf("saved %+v", vs)
	}
	h := m.History()
	if len(h) != 1 || h[0].Actor != int64(actor) || h[0].Kind != "config" || h[0].Action != "agent.saved" || h[0].Summary != "engineer: instructions saved (version 2)" ||
		!strings.Contains(string(h[0].Before), `"version":1`) || !strings.Contains(string(h[0].After), `"version":2`) {
		t.Fatalf("history %+v", h)
	}
}

func TestInstructionsRefusals(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	_, err := s.SaveInstructions(ctx, actor, "engineer", " Build it.\n")
	refused(t, err, 422, "Nothing changed: these are the instructions of version 1.")
	_, err = s.SaveInstructions(ctx, actor, "engineer", "  ")
	refused(t, err, 422, "The instructions cannot be empty")
	_, err = s.SaveInstructions(ctx, actor, "nobody", "x")
	refused(t, err, 404, `There is no agent "nobody".`)
	_, err = s.SaveInstructions(ctx, 0, "engineer", "x")
	refused(t, err, 400, "actor")
	if len(m.Versions("engineer")) != 1 || len(m.History()) != 0 {
		t.Fatal("a refused save wrote something")
	}
}

func TestConfigSaveAndEveryRule(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	c := cfg()
	c.Model, c.Effort, c.MaxTurns = "sonnet", "high", " 40 "
	n, err := s.SaveConfig(ctx, actor, "engineer", c)
	if err != nil || n != 2 {
		t.Fatalf("version %d, %v", n, err)
	}
	if v := m.Versions("engineer")[1]; v.Model != "sonnet" || v.Effort != "high" || v.MaxTurns != 40 || v.Instructions != "Build it." {
		t.Fatalf("saved %+v", v)
	}
	if h := m.History(); len(h) != 1 || h[0].Summary != "engineer: config saved (version 2)" || !strings.Contains(string(h[0].Before), `"model":"opus"`) || !strings.Contains(string(h[0].After), `"model":"sonnet"`) {
		t.Fatalf("history %+v", h)
	}
	bad := func(edit func(*agents.Config), code int, words string) {
		t.Helper()
		c := cfg()
		edit(&c)
		_, err := s.SaveConfig(ctx, actor, "engineer", c)
		refused(t, err, code, words)
	}
	bad(func(c *agents.Config) { c.Provider = "nope" }, 422, `Provider "nope" does not exist.`)
	bad(func(c *agents.Config) { c.Provider, c.Model, c.Harness = "off", "x", "pi" }, 422, "Provider off is switched off.")
	bad(func(c *agents.Config) { c.Model = "gpt" }, 422, `Provider anthropic has no enabled model "gpt".`)
	bad(func(c *agents.Config) { c.SubagentModel = "gpt" }, 422, "It belongs to router.")
	bad(func(c *agents.Config) { c.SubagentModel = "nowhere" }, 422, `The subagent model "nowhere" is not an enabled model of provider anthropic.`)
	bad(func(c *agents.Config) { c.Effort = "extreme" }, 422, "Effort must be low, medium, high or max.")
	bad(func(c *agents.Config) { c.MaxTurns = "-3" }, 422, "Max turns is a positive number")
	bad(func(c *agents.Config) { c.MaxTurns = "many" }, 422, "Max turns is a number")
	bad(func(c *agents.Config) { c.Harness = "ghost" }, 422, `The harness "ghost" is not installed.`)
	bad(func(c *agents.Config) { c.Provider, c.Model, c.Harness = "router", "gpt", "raw" }, 422, "Harness raw has not passed its contract test")
	bad(func(c *agents.Config) { c.Harness = "pi" }, 422, "Harness pi cannot use provider anthropic: it accepts bearer, none, the provider uses anthropic_oauth.")
	bad(func(c *agents.Config) { c.Skills = ptr("bad name!") }, 422, "The skills field:")
	if len(m.Versions("engineer")) != 2 || len(m.History()) != 1 {
		t.Fatal("a refused save wrote something")
	}
}

func ptr(s string) *string { return &s }

func TestConfigSkillsAndPermissionsKeepWhatTheFormDoesNotCarry(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	c := cfg()
	c.Skills = ptr("a, b\na")
	c.Perms = dom.PermsForm{Fields: map[string]string{"description": "rw"}, Actions: map[string][]string{"create_card": {"off", "on"}}}
	if _, err := s.SaveConfig(ctx, actor, "engineer", c); err != nil {
		t.Fatal(err)
	}
	v := m.Versions("engineer")[1]
	if strings.Join(v.Skills, ",") != "a,b" || v.Permissions.Fields["description"] != "rw" || !v.Permissions.Actions["create_card"] {
		t.Fatalf("saved %+v", v)
	}
	if _, err := s.SaveConfig(ctx, actor, "engineer", cfg()); err != nil { // no skills field, no perms: both kept
		t.Fatal(err)
	}
	if v := m.Versions("engineer")[2]; strings.Join(v.Skills, ",") != "a,b" || v.Permissions.Fields["description"] != "rw" {
		t.Fatalf("a form without the fields changed them: %+v", v)
	}
}

func TestAChangeThatFailsLeavesNoHalfWrite(t *testing.T) {
	s, m := fixture(t)
	c := cfg()
	c.Model = "gpt"
	if _, err := s.SaveConfig(context.Background(), actor, "engineer", c); err == nil {
		t.Fatal("saved a model the provider does not offer")
	}
	if got, _, _ := s.Agent(context.Background(), "engineer"); got.Version != 1 || len(m.History()) != 0 {
		t.Fatalf("current %+v", got)
	}
}

func TestChoicesFollowTheProvider(t *testing.T) {
	s, _ := fixture(t)
	ctx := context.Background()
	c, err := s.Choose(ctx, "router", "claude", true)
	if err != nil || len(c.Providers) != 2 || strings.Join(c.Models, ",") != "gpt,sonnet-r" {
		t.Fatalf("%+v %v", c, err)
	}
	if len(c.Harnesses) != 2 || c.Harnesses[0].Name != "claude" || c.Harnesses[0].On || c.Harnesses[1].Name != "pi" || !c.Harnesses[1].On {
		t.Fatalf("with follow the harness moves to one that works: %+v", c.Harnesses)
	}
	c, _ = s.Choose(ctx, "router", "claude", false)
	if !c.Harnesses[0].On || c.Harnesses[1].On {
		t.Fatalf("without follow the kept one stays: %+v", c.Harnesses)
	}
}

func TestInstructionsOfCommonAndProject(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	n, err := s.SaveCommon(ctx, actor, "Be kind.\r\n")
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, err = s.SaveProject(ctx, actor, "shop", "Use Go."); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, err = s.SaveCommon(ctx, actor, "Be kind and brief."); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	c, _ := s.Common(ctx)
	p, _ := s.Project(ctx, "shop")
	if c.Text != "Be kind and brief." || c.Version != 2 || len(c.Versions) != 2 || p.Text != "Use Go." || p.Version != 1 {
		t.Fatalf("common %+v project %+v", c, p)
	}
	h := m.History()
	if len(h) != 3 || h[0].ProjectID != nil || h[0].Action != "instructions.saved" || h[0].Summary != "common rules saved (version 1)" ||
		h[1].ProjectID == nil || *h[1].ProjectID != m.ProjectID("shop") || h[1].Summary != "project instructions of shop saved (version 1)" {
		t.Fatalf("history %+v", h)
	}
}

func TestInstructionRefusals(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	_, err := s.SaveCommon(ctx, actor, " \n")
	refused(t, err, 422, "These instructions cannot be empty")
	s.SaveCommon(ctx, actor, "Be kind.")
	_, err = s.SaveCommon(ctx, actor, "  Be kind.\n")
	refused(t, err, 422, "Nothing changed: this is version 1.")
	_, err = s.SaveProject(ctx, actor, "ghost", "x")
	refused(t, err, 404, `There is no project "ghost".`)
	_, err = s.Project(ctx, "ghost")
	refused(t, err, 404, "no project")
	_, err = s.SaveCommon(ctx, 0, "x")
	refused(t, err, 400, "actor")
	if len(m.Instructions("")) != 1 || len(m.History()) != 1 {
		t.Fatal("a refused save wrote something")
	}
}

func TestSaveProjectNeedsAProject(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	for _, slug := range []string{"", "ghost"} {
		_, err := s.SaveProject(ctx, actor, slug, "Sneaky.")
		refused(t, err, 404, "There is no project")
	}
	if len(m.Instructions("")) != 0 || len(m.History()) != 0 {
		t.Fatal("a refused project save wrote common rules or history")
	}
	s.SaveCommon(ctx, actor, "Be kind.")
	c, _ := s.Common(ctx)
	if len(c.Versions) != 1 || c.Versions[0].Note != agents.SetupNote {
		t.Fatalf("%+v", c.Versions)
	}
}

func blank() agents.NewAgent {
	return agents.NewAgent{Name: "writer", RoleSummary: "Writes the docs", MoveRole: "engineer", Provider: "router", Model: "gpt", Harness: "pi", Instructions: "  Write.\r\n"}
}

func TestACreatedBlankAgentIsVersionOneWithHistory(t *testing.T) {
	s, m := fixture(t)
	m.SetRole("engineer", "engineer")
	n, err := s.Create(context.Background(), actor, blank())
	if err != nil || n != 1 {
		t.Fatalf("version %d, %v", n, err)
	}
	vs := m.Versions("writer")
	if len(vs) != 1 || vs[0].Version != 1 || vs[0].Instructions != "Write." || vs[0].Provider != "router" || vs[0].Model != "gpt" || vs[0].Harness != "pi" || vs[0].Effort != "medium" || vs[0].Note != agents.SetupNote {
		t.Fatalf("saved %+v", vs)
	}
	for _, k := range []string{"description", "criteria_text", "criteria_grades"} {
		if vs[0].Permissions.Fields[k] != "ro" {
			t.Errorf("field %s is %q, a new agent starts read-only", k, vs[0].Permissions.Fields[k])
		}
	}
	if got := m.RoleOf("writer"); got != "engineer" || m.SummaryOf("writer") != "Writes the docs" {
		t.Errorf("role %q summary %q", got, m.SummaryOf("writer"))
	}
	h := m.History()
	if len(h) != 1 || h[0].Actor != int64(actor) || h[0].Kind != "config" || h[0].Action != "agent.created" || h[0].Summary != "writer: agent created (version 1)" || !strings.Contains(string(h[0].After), `"model":"gpt"`) {
		t.Fatalf("history %+v", h)
	}
	l, err := s.List(context.Background())
	if err != nil || len(l) != 2 || l[1].Name != "writer" || l[1].Provider != "router" || l[1].Version != 1 {
		t.Fatalf("list %+v %v", l, err)
	}
}

func TestACopyTakesTheCurrentVersionWhole(t *testing.T) {
	s, m := fixture(t)
	m.SetRole("engineer", "engineer")
	ctx := context.Background()
	sk := "local/a, local/b"
	c := cfg()
	c.Skills = &sk
	c.Perms = dom.PermsForm{Fields: map[string]string{"description": "rw"}, Actions: map[string][]string{"ask_owner": {"off", "on"}}}
	if _, err := s.SaveConfig(ctx, actor, "engineer", c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveInstructions(ctx, actor, "engineer", "Build it twice."); err != nil {
		t.Fatal(err)
	}
	n, err := s.Create(ctx, actor, agents.NewAgent{Name: "engineer-2", RoleSummary: "A second builder", CopyOf: "engineer"})
	if err != nil || n != 1 {
		t.Fatalf("version %d, %v", n, err)
	}
	src, cp := m.Versions("engineer")[2], m.Versions("engineer-2")[0]
	if cp.Version != 1 || cp.Name != "engineer-2" || cp.AgentID == src.AgentID || cp.Instructions != "Build it twice." || cp.Model != "opus" || cp.Harness != "claude" || cp.Provider != "anthropic" ||
		strings.Join(cp.Skills, ",") != "local/a,local/b" || cp.Permissions.Fields["description"] != "rw" || !cp.Permissions.Actions["ask_owner"] || !strings.Contains(cp.Note, "copy of engineer") {
		t.Fatalf("copy %+v of %+v", cp, src)
	}
	if len(m.Versions("engineer")) != 3 {
		t.Errorf("the source gained a version")
	}
	if m.RoleOf("engineer-2") != "engineer" {
		t.Errorf("a copy keeps the source's move role when none is given: %q", m.RoleOf("engineer-2"))
	}
}

func TestACreateIsRefusedInWordsAndWritesNothing(t *testing.T) {
	s, m := fixture(t)
	m.AddAgent("deputy-owner", "anthropic", "opus", "claude", "Decide.")
	m.SetRole("deputy-owner", "deputy-owner")
	m.AddArchived("old")
	m.SetRole("engineer", "engineer")
	ctx := context.Background()
	with := func(f func(*agents.NewAgent)) agents.NewAgent { x := blank(); f(&x); return x }
	for _, c := range []struct {
		name  string
		in    agents.NewAgent
		code  int
		words string
	}{
		{"taken", with(func(x *agents.NewAgent) { x.Name = "engineer" }), 422, "already an agent"},
		{"archived", with(func(x *agents.NewAgent) { x.Name = "old" }), 422, "archived"},
		{"upper case", with(func(x *agents.NewAgent) { x.Name = "Writer" }), 422, "lower-case"},
		{"spaces", with(func(x *agents.NewAgent) { x.Name = "the writer" }), 422, "lower-case"},
		{"empty name", with(func(x *agents.NewAgent) { x.Name = "" }), 422, "name"},
		{"bad model", with(func(x *agents.NewAgent) { x.Model = "nope" }), 422, `no enabled model "nope"`},
		{"model of another provider", with(func(x *agents.NewAgent) { x.Model = "opus" }), 422, "no enabled model"},
		{"provider off", with(func(x *agents.NewAgent) { x.Provider, x.Model = "off", "x" }), 422, "switched off"},
		{"no such provider", with(func(x *agents.NewAgent) { x.Provider = "zzz" }), 422, "does not exist"},
		{"harness unproven", with(func(x *agents.NewAgent) { x.Harness = "raw" }), 422, "contract test"},
		{"harness not for the provider", with(func(x *agents.NewAgent) { x.Harness = "claude" }), 422, "cannot use provider"},
		{"no harness", with(func(x *agents.NewAgent) { x.Harness = "" }), 422, "harness"},
		{"no instructions", with(func(x *agents.NewAgent) { x.Instructions = " " }), 422, "instructions cannot be empty"},
		{"unknown role", with(func(x *agents.NewAgent) { x.MoveRole = "wizard" }), 422, "move role"},
		{"the deputy role", with(func(x *agents.NewAgent) { x.MoveRole = "deputy-owner" }), 422, "move role"},
		{"a copy of the deputy-owner", agents.NewAgent{Name: "c", CopyOf: "deputy-owner"}, 422, "one agent with the move role"},
		{"copy of nobody", agents.NewAgent{Name: "c", CopyOf: "nobody"}, 404, `There is no agent "nobody"`},
	} {
		_, err := s.Create(ctx, actor, c.in)
		if !errors.As(err, new(contract.Refusal)) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		refused(t, err, c.code, c.words)
	}
	if _, err := s.Create(ctx, 0, blank()); err == nil {
		t.Errorf("no actor")
	}
	if len(m.Versions("writer")) != 0 || len(m.History()) != 0 {
		t.Errorf("a refused create wrote: %v %v", m.Versions("writer"), m.History())
	}
}

func TestMoveRolesAreTheOnesTheAgentsCarry(t *testing.T) {
	s, m := fixture(t)
	m.AddAgent("reviewer", "anthropic", "opus", "claude", "Review.")
	m.SetRole("engineer", "engineer")
	m.SetRole("reviewer", "reviewer")
	m.AddAgent("deputy-owner", "anthropic", "opus", "claude", "Decide.")
	m.SetRole("deputy-owner", "deputy-owner") // not offered: no new agent has it
	got, err := s.MoveRoles(context.Background())
	if err != nil || strings.Join(got, ",") != "engineer,reviewer" {
		t.Fatalf("%v %v", got, err)
	}
}

// Slice 10: an agent's reach (open web, accepting the token exposure, no tool servers) is its own save, with its own history row naming the switches. A Config save keeps it as it was; a
// switch on needs the one it depends on; a copy of an agent starts with none of it.
func TestReachIsItsOwnVersionWithItsOwnHistoryAndAConfigSaveKeepsIt(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	n, err := s.SaveReach(ctx, actor, "engineer", agents.Reach{OpenWeb: true, AcceptTokenExposure: true, NoToolServers: true, Browser: true})
	if err != nil || n != 2 {
		t.Fatalf("version %d, %v", n, err)
	}
	v := m.Versions("engineer")[1]
	if !v.OpenWeb || !v.AcceptTokenExposure || !v.NoToolServers || !v.Browser {
		t.Fatalf("saved %+v", v)
	}
	h := m.History()
	if len(h) != 1 || h[0].Action != "agent.reach" || !strings.Contains(h[0].Summary, "accepts that its token is exposed") || !strings.Contains(string(h[0].After), `"accept_token_exposure":true`) || !strings.Contains(string(h[0].Before), `"accept_token_exposure":false`) {
		t.Fatalf("history %+v", h)
	}
	c := cfg()
	c.Model = "sonnet"
	if _, err := s.SaveConfig(ctx, actor, "engineer", c); err != nil {
		t.Fatal(err)
	}
	if v := m.Versions("engineer")[2]; !v.OpenWeb || !v.AcceptTokenExposure || !v.NoToolServers || !v.Browser {
		t.Errorf("a Config save changed the reach: %+v", v)
	}
	if _, err := s.SaveInstructions(ctx, actor, "engineer", "Other words."); err != nil {
		t.Fatal(err)
	}
	if v := m.Versions("engineer")[3]; !v.OpenWeb || !v.AcceptTokenExposure || !v.NoToolServers || !v.Browser {
		t.Errorf("an instructions save changed the reach: %+v", v)
	}
	_, err = s.SaveReach(ctx, actor, "engineer", agents.Reach{OpenWeb: true, AcceptTokenExposure: true, NoToolServers: true, Browser: true})
	refused(t, err, 422, "Nothing changed")
	// the 9A rule (Fable on #131): the exposure is accepted only for an agent that can change nothing, so never with tool servers (the deputy-owner)
	_, err = s.SaveReach(ctx, actor, "engineer", agents.Reach{OpenWeb: true, AcceptTokenExposure: true})
	refused(t, err, 422, "no tool servers")
	_, err = s.SaveReach(ctx, 0, "engineer", agents.Reach{})
	refused(t, err, 400, "actor")
}

func TestACopyStartsWithNoReach(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	if _, err := s.SaveReach(ctx, actor, "engineer", agents.Reach{OpenWeb: true, AcceptTokenExposure: true, NoToolServers: true, Browser: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, actor, agents.NewAgent{Name: "engineer-2", CopyOf: "engineer"}); err != nil {
		t.Fatal(err)
	}
	if cp := m.Versions("engineer-2")[0]; cp.OpenWeb || cp.AcceptTokenExposure || cp.NoToolServers || cp.Browser {
		t.Errorf("a copy took the source's reach: %+v", cp)
	}
}

// An acceptance that means nothing is stored as off: the form hides the box then, and a hidden box is still posted.
func TestAnExposureThatMeansNothingIsStoredAsOff(t *testing.T) {
	s, m := fixture(t)
	ctx := context.Background()
	all := agents.Reach{OpenWeb: true, AcceptTokenExposure: true, NoToolServers: true}
	if _, err := s.SaveReach(ctx, actor, "engineer", all); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveReach(ctx, actor, "engineer", agents.Reach{AcceptTokenExposure: true, NoToolServers: true}); err != nil {
		t.Fatal(err)
	}
	if v := m.Versions("engineer")[2]; v.OpenWeb || v.AcceptTokenExposure {
		t.Errorf("open web off kept the acceptance: %+v", v)
	}
	if h := m.History(); strings.Contains(h[1].Summary, "exposed") {
		t.Errorf("history says it was accepted: %q", h[1].Summary)
	}
	m.AddAgent("keyed", "router", "gpt", "pi", "Work.")
	if _, err := s.SaveReach(ctx, actor, "keyed", agents.Reach{OpenWeb: true, AcceptTokenExposure: true}); err != nil {
		t.Fatalf("a broker-held key needs no acceptance, so no tool servers is not asked for: %v", err)
	}
	if v := m.Versions("keyed")[1]; !v.OpenWeb || v.AcceptTokenExposure {
		t.Errorf("a broker-held key: %+v", v)
	}
	list, err := s.UoW.Read().Agents().List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.TokenExposed {
			t.Errorf("%s is marked", a.Name)
		}
	}
}

// memory records what Create asked of the memory service.
type memory struct {
	refuse error
	saved  int
}

func (m *memory) CheckName(context.Context, string) error { return m.refuse }
func (m *memory) AfterSave(context.Context)               { m.saved++ }

func TestASavedAgentGetsItsMemoryAndARefusedOneDoesNot(t *testing.T) {
	s, _ := fixture(t)
	m := &memory{refuse: contract.Refuse(422, "too long for a notebook")}
	s.Memory = m
	_, err := s.Create(context.Background(), 1, bare())
	refused(t, err, 422, "notebook")
	m.refuse = nil
	if _, err := s.Create(context.Background(), 1, bare()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(context.Background(), 1, bare()); err == nil {
		t.Fatal("the name is taken")
	}
	if m.saved != 1 {
		t.Fatalf("memory is made once, for the agent that was saved: %d", m.saved)
	}
}

func bare() agents.NewAgent {
	a := blank()
	a.MoveRole = ""
	return a
}
