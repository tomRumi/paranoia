package actions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/actions"
	dagents "agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/config"
	denv "agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	prdom "agent_orchestrator/pkg/domain/projects"
	dsch "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/domain/settings"
	dwf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	svcset "agent_orchestrator/pkg/service/settings"
)

const deputy contract.ActorID = 42

// rec records which service method was called and as whom.
type rec struct {
	calls  []string
	by     []int64
	fail   error
	paused []bool
	keys   []string
	failOn map[string]error    // a method that fails whatever the call
	edit   []any               // what the last cards.EditBacklog was given: title, body, tags
	in     dsch.Input          // the last schedule input a fake schedules service was given
	recipe actions.ImageRecipe // the saved image recipe the fake images service reads

	allSkills              bool     // the local source gives every run all its skills
	agentSkills, envSkills []string // the deputy-owner's own list (nil: dsrc/review, own-skill) and the system project environment's
}

func (r *rec) hit(m string, by int64) error {
	r.calls = append(r.calls, m)
	r.by = append(r.by, by)
	if err := r.failOn[m]; err != nil {
		return err
	}
	return r.fail
}

type wf struct{ r *rec }

// sc is the schedules service.
type sc struct{ r *rec }

func (f sc) List(context.Context) ([]dsch.Schedule, error) {
	return []dsch.Schedule{{ID: 3, Name: "Weekly updates", Prompt: "Check.", Spec: "weekly on monday at 07:00", Enabled: true, NextRunAt: time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC), LastStatus: "ok", LastNote: "fine"}}, f.r.hit("schedules.List", 0)
}
func (f sc) Create(_ context.Context, by contract.ActorID, in dsch.Input) (int64, error) {
	f.r.in = in
	return 4, f.r.hit("schedules.Create", int64(by))
}
func (f sc) Update(_ context.Context, by contract.ActorID, _ int64, in dsch.Input) error {
	f.r.in = in
	return f.r.hit("schedules.Update", int64(by))
}
func (f sc) Remove(_ context.Context, by contract.ActorID, _ int64) error {
	return f.r.hit("schedules.Remove", int64(by))
}

func (f wf) Workflow(_ context.Context, slug string) (dwf.Workflow, error) {
	g, _ := graph.Parse([]byte(`{"schema":1}`))
	owner := map[string]string{"ao-wf": "paranoia", "shop-wf": "shop"}[slug] // a project's own workflow names its project
	return dwf.Workflow{Slug: slug, Name: "W", Version: 4, VersionID: 99, G: g, Owner: owner}, f.r.hit("workflows.Workflow", 0)
}

func (f wf) ProjectWorkflow(_ context.Context, project string) (string, error) {
	return "project-" + project, f.r.hit("workflows.ProjectWorkflow", 0)
}

func (f wf) Save(_ context.Context, by contract.ActorID, _ string, _ int64, _ string, g *graph.Graph) (int, error) {
	if g == nil {
		panic("no graph")
	}
	return 3, f.r.hit("workflows.Save", int64(by))
}
func (f wf) VersionGraph(context.Context, string, int) (*graph.Graph, error) {
	return nil, nil
}

func (f wf) SaveMoves(_ context.Context, by contract.ActorID, _ string, _ int64, _ string, _ []string) (int, *graph.Graph, error) {
	return 3, nil, f.r.hit("workflows.SaveMoves", int64(by))
}
func (f wf) Restore(_ context.Context, by contract.ActorID, _ string, _ int64, _ int) (int, error) {
	return 3, f.r.hit("workflows.Restore", int64(by))
}
func (f wf) UpdateFromTemplate(_ context.Context, by contract.ActorID, _, _ string, _, _ int64) (int, string, error) {
	return 3, "w", f.r.hit("workflows.UpdateFromTemplate", int64(by))
}
func (f wf) New(_ context.Context, by contract.ActorID, slug, _, _ string) (string, error) {
	return slug, f.r.hit("workflows.New", int64(by))
}

func (r *rec) deputySkills() []string {
	if r.agentSkills != nil {
		return r.agentSkills
	}
	return []string{"dsrc/review", "own-skill"}
}

type ag struct{ r *rec }

func (f ag) Agent(_ context.Context, name string) (dagents.Version, []dagents.VersionRow, error) {
	if name == actions.DeputyAgent { // what the deputy-owner runs on: a provider and skills from a source and from the local one (a bare name)
		return dagents.Version{Name: name, Version: 1, Provider: "dprov", Model: "m", Skills: f.r.deputySkills()}, nil, f.r.hit("agents.Agent", 0)
	}
	return dagents.Version{Name: name, Version: 3, Instructions: "text", Provider: "p", Model: "m", MaxTurns: 7, Skills: []string{"a/b", "c/d"},
		Permissions: contract.Perms{Fields: map[string]string{"description": "rw"}, Actions: map[string]bool{"ask_owner": true}}}, nil, f.r.hit("agents.Agent", 0)
}
func (f ag) Common(context.Context) (agents.Instructions, error) {
	return agents.Instructions{Text: "common", Version: 2}, f.r.hit("agents.Common", 0)
}
func (f ag) Project(_ context.Context, slug string) (agents.Instructions, error) {
	return agents.Instructions{Text: "project " + slug, Version: 2}, f.r.hit("agents.Project", 0)
}

func (f ag) Create(_ context.Context, by contract.ActorID, _ agents.NewAgent) (int, error) {
	return 1, f.r.hit("agents.Create", int64(by))
}

func (f ag) SaveInstructions(_ context.Context, by contract.ActorID, _, _ string) (int, error) {
	return 2, f.r.hit("agents.SaveInstructions", int64(by))
}
func (f ag) SaveConfig(_ context.Context, by contract.ActorID, _ string, _ agents.Config) (int, error) {
	return 2, f.r.hit("agents.SaveConfig", int64(by))
}
func (f ag) SaveCommon(_ context.Context, by contract.ActorID, _ string) (int, error) {
	return 2, f.r.hit("agents.SaveCommon", int64(by))
}
func (f ag) SaveProject(_ context.Context, by contract.ActorID, _, _ string) (int, error) {
	return 2, f.r.hit("agents.SaveProject", int64(by))
}

// envs is what Find knows, by name or by project; the registry's policy reads it.
var envs = map[string]denv.Current{
	"shop-env":    {Name: "shop-env", Kind: denv.KindProject, Project: "shop", Version: 5, Image: denv.Image{Ref: "img:1"}, Limits: denv.Limits{Memory: "2g", CPUs: 1, Pids: 100, StateMB: 10}, Egress: []denv.EgressRow{{Host: "a.example"}}, Slots: map[string]denv.SlotAnswer{"build": {Server: 5}, "none": {None: true}}},
	"tpl":         {Name: "tpl", Kind: denv.KindTemplate},
	"agent-build": {Name: "agent-build", Kind: denv.KindProject, Project: "other", Version: 1},
	"deputy-ops":  {Name: "deputy-ops", Kind: denv.KindProject, Project: "paranoia", ProjectKind: denv.SystemProject},
	"paranoia-en": {Name: "paranoia-en", Kind: denv.KindProject, Project: "paranoia", ProjectKind: denv.SystemProject, Extra: []int64{9}, Slots: map[string]denv.SlotAnswer{"s": {Server: 10}, "n": {None: true}}},
}

type en struct{ r *rec }

func (f en) Find(_ context.Context, ref environment.Ref) (denv.Current, error) {
	f.r.hit("environments.Find", 0)
	if err := f.r.failOn["environments.Find"]; err != nil {
		return denv.Current{}, err
	}
	if ref.System {
		c := envs["paranoia-en"]
		c.Skills = f.r.envSkills
		return c, nil
	}
	if ref.Project == "shop" {
		return envs["shop-env"], nil
	}
	if ref.Project == "paranoia" {
		return envs["paranoia-en"], nil
	}
	if c, ok := envs[ref.Name]; ok {
		return c, nil
	}
	return denv.Current{}, contract.Refuse(404, "no such environment")
}

// CardLessTools is the plan of the deputy-owner's own run in the system project (the real one is store.PlanInputs, card-less key, over Compose): what its environment ticks (ext), every
// all-runs http server (memo2) and its own (deputy_t). A slot's answer is not in it: no node asks for a slot, which the policy's margin covers.
func (f en) CardLessTools(_ context.Context, project, agent string) ([]denv.ToolUse, error) {
	if err := f.r.hit("environments.CardLessTools", 0); err != nil && f.r.failOn["environments.CardLessTools"] != nil {
		return nil, err
	}
	if project != "" || agent != actions.DeputyAgent {
		return nil, contract.Refuse(404, "no such run")
	}
	return []denv.ToolUse{{ID: 9, Name: "ext", Why: denv.WhyEnv}, {ID: 8, Name: "memo2", Why: denv.WhyEveryRun}, {ID: 7, Name: "deputy_t", Why: denv.WhyOwn}}, nil
}

func (f en) Save(_ context.Context, by int64, _ environment.Ref, _ environment.Input) (int, error) {
	return 4, f.r.hit("environments.Save", by)
}
func (f en) PinImage(_ context.Context, by int64, _, _ string) (int, error) {
	return 4, f.r.hit("environments.PinImage", by)
}

type pr struct{ r *rec }

func (f pr) Page(_ context.Context, slug string) (prdom.Project, []prdom.VersionRow, error) {
	return prdom.Project{Slug: slug, System: slug == "paranoia", Goals: "g", MaxAgents: 2, WIPLimit: 3, Active: true, Evidence: []byte(`{"kind":"web","url":"https://x.example","pages":["/a","/b"]}`)}, nil, f.r.hit("projects.Page", 0)
}

func (f pr) SaveSettings(_ context.Context, by contract.ActorID, _ string, _ prdom.Settings, from string) error {
	if from == "" {
		panic("no from")
	}
	return f.r.hit("projects.SaveSettings", int64(by))
}

type st struct{ r *rec }

func (f st) Limits(context.Context) (svcset.LimitsPage, error) {
	return svcset.LimitsPage{NoProgress: 30, Horizon: 4, Rows: []settings.LimitRow{{Key: "backoff_minutes", Value: "5"}, {Key: "never_alone", Value: "spend money"}}}, f.r.hit("settings.Limits", 0)
}

func (f st) SaveRunLimits(_ context.Context, by contract.ActorID, _, _ int) error {
	return f.r.hit("settings.SaveRunLimits", int64(by))
}
func (f st) SaveBuildLimits(_ context.Context, by contract.ActorID, _ settings.BuildLimits) error {
	return f.r.hit("settings.SaveBuildLimits", int64(by))
}
func (f st) SaveLimit(_ context.Context, by contract.ActorID, key, _ string) error {
	f.r.keys = append(f.r.keys, key)
	return f.r.hit("settings.SaveLimit", int64(by))
}
func (f st) SetPaused(_ context.Context, by contract.ActorID, paused bool) error {
	f.r.paused = append(f.r.paused, paused)
	return f.r.hit("settings.SetPaused", int64(by))
}

type pv struct {
	r   *rec
	key string // the key Add was given
}

func (f *pv) Add(_ context.Context, by int64, _ string, _ integrations.AuthKind, _, key string) (svc.Added, error) {
	f.key = key
	return svc.Added{Provider: integrations.Provider{Name: "p"}}, f.r.hit("providers.Add", by)
}
func (f *pv) Check(_ context.Context, by int64, _ string) (integrations.Check, error) {
	return integrations.Check{}, f.r.hit("providers.Check", by)
}
func (f *pv) SetEnabled(_ context.Context, by int64, _ string, _ bool) error {
	return f.r.hit("providers.SetEnabled", by)
}
func (f *pv) Remove(_ context.Context, by int64, _ string) error {
	return f.r.hit("providers.Remove", by)
}
func (f *pv) AddModels(_ context.Context, by int64, _ string, _ []integrations.ModelSpec) error {
	return f.r.hit("providers.AddModels", by)
}
func (f *pv) ChangeModel(_ context.Context, by int64, _ string, _ svc.ModelChange) error {
	return f.r.hit("providers.ChangeModel", by)
}

// servers is what Get and List know.
var servers = map[string]integrations.ToolServer{
	"ci":       {ID: 5, Name: "ci", Transport: "http", URL: "http://x"},
	"memory":   {ID: 6, Name: "memory", Seeded: true},
	"memo2":    {ID: 8, Name: "memo2", Transport: "http", AllRuns: true, Auth: integrations.ToolAuth{Kind: integrations.SignInTemplate}}, // a memory server a person has edited: not Seeded
	"deputy_t": {ID: 7, Name: "deputy_t", OwnerAgent: "deputy-owner"},
	"ext":      {ID: 9, Name: "ext", Transport: "http", URL: "http://e"},      // ordinary, but ticked in the system environment's Extra
	"slotted":  {ID: 10, Name: "slotted", Transport: "http", URL: "http://s"}, // ordinary, but the answer of a slot of the system environment
	"scoped":   {ID: 11, Name: "scoped", Transport: "http", URL: "http://c", Scope: integrations.Scope{ProjectID: 1, Project: "paranoia"}},
	"shopsrv":  {ID: 12, Name: "shopsrv", Transport: "http", URL: "http://shop", Scope: integrations.Scope{ProjectID: 2, Project: "shop"}},
}

type ts struct{ r *rec }

func (f ts) Get(_ context.Context, name string) (integrations.ToolServer, error) {
	if err := f.r.failOn["toolservers.Get"]; err != nil {
		f.r.hit("toolservers.Get", 0)
		return integrations.ToolServer{}, err
	}
	f.r.hit("toolservers.Get", 0)
	if x, ok := servers[name]; ok {
		return x, nil
	}
	return integrations.ToolServer{}, contract.Refuse(404, "There is no tool server named %q.", name)
}
func (f ts) List(context.Context) ([]integrations.ToolServer, error) {
	if err := f.r.hit("toolservers.List", 0); f.r.failOn["toolservers.List"] != nil {
		return nil, err
	}
	out := []integrations.ToolServer{}
	for _, n := range []string{"ci", "memory", "deputy_t", "memo2", "ext", "slotted", "scoped", "shopsrv"} {
		out = append(out, servers[n])
	}
	return out, nil
}

func (f ts) Save(_ context.Context, by int64, _ integrations.ToolServer, _ bool) error {
	return f.r.hit("toolservers.Save", by)
}
func (f ts) Remove(_ context.Context, by int64, _ string) error {
	return f.r.hit("toolservers.Remove", by)
}
func (f ts) Check(context.Context, string) (svc.Checked, error) {
	return svc.Checked{}, f.r.hit("toolservers.Check", 0)
}

type sk struct{ r *rec }

func (f sk) Add(_ context.Context, by int64, _, _, _, _ string) (svc.SourceAdded, error) {
	return svc.SourceAdded{}, f.r.hit("skillsources.Add", by)
}
func (f sk) Fetch(context.Context, string) (integrations.Check, error) {
	return integrations.Check{}, f.r.hit("skillsources.Fetch", 0)
}
func (f sk) Probe(context.Context, string) (integrations.Check, error) {
	return integrations.Check{}, f.r.hit("skillsources.Probe", 0)
}
func (f sk) Remove(_ context.Context, by int64, _ string) error {
	return f.r.hit("skillsources.Remove", by)
}

func (f sk) List(context.Context) ([]svc.SourceListing, error) {
	return []svc.SourceListing{{Source: integrations.SkillSource{Name: "local"}, Skills: []integrations.Skill{{Source: "local", Name: "own-skill", Description: "d"}}}}, f.r.hit("skillsources.List", 0)
}
func (f sk) Get(context.Context, string) (svc.SourceListing, error) {
	return svc.SourceListing{Source: integrations.SkillSource{Name: "local", AllSkills: f.r.allSkills}}, f.r.hit("skillsources.Get", 0)
}
func (f sk) Skill(_ context.Context, source, name string) (integrations.Skill, string, error) {
	return integrations.Skill{Source: source, Name: name}, "text of " + name, f.r.hit("skillsources.Skill", 0)
}

type ls struct{ r *rec }

func (f ls) Save(_ context.Context, by int64, who, name, _ string, _ svc.SkillWrite) (svc.SavedSkill, error) {
	f.r.keys = append(f.r.keys, who+" "+name)
	return svc.SavedSkill{Name: name, Version: 1}, f.r.hit("skills.Save", by)
}

type od struct{ r *rec }

func (f od) SaveOrderOf(_ context.Context, _ string, _ []string, by contract.ActorID) error {
	return f.r.hit("orders.SaveOrderOf", int64(by))
}

func (f od) SetWaitOf(_ context.Context, _, _, _ string, _ bool, by contract.ActorID) error {
	return f.r.hit("orders.SetWaitOf", int64(by))
}

func services(r *rec) (actions.Services, *pv) {
	p := &pv{r: r}
	return actions.Services{Workflows: wf{r}, Agents: ag{r}, Environments: en{r}, Projects: pr{r}, Settings: st{r}, Providers: p, ToolServers: ts{r}, SkillSources: sk{r}, Skills: ls{r},
		Cards: cd{r}, Provision: pn{r}, CodeHosts: ch{r}, Images: im{r}, Deploy: dp{r: r}, Schedules: sc{r}, Moves: mv{r}, Orders: od{r}}, p
}

// gateway is the registry over the fakes, with the classes in on switched on, and every ping kept.
func gateway(r *rec, on ...string) (*actions.Gateway, *[]string, *pv) {
	s, p := services(r)
	var pings []string
	g := &actions.Gateway{Actions: actions.Registry(s),
		On: func(_ context.Context, class string) (bool, error) {
			for _, c := range on {
				if c == class {
					return true, nil
				}
			}
			return false, nil
		},
		Policy: actions.PolicyOf(s),
		Ping:   func(_ context.Context, title, text string) error { pings = append(pings, title+" | "+text); return nil },
		Logf:   func(string, ...any) {}}
	return g, &pings, p
}

// sample is an input each action accepts.
var sample = map[string]string{
	"workflows_save":                 `{"slug":"w","base":1,"graph":{"schema":1}}`,
	"workflows_save_moves":           `{"slug":"w","base":1,"role":"engineer","ticked":["a"]}`,
	"workflows_restore":              `{"slug":"w","base":2,"n":1}`,
	"workflows_update_from_template": `{"project":"p","pick":"t","base":1,"template_base":2}`,
	"workflows_new":                  `{"slug":"w","name":"W"}`,
	"agents_save_instructions":       `{"agent":"engineer","text":"x"}`,
	"agents_save_config":             `{"agent":"engineer","config":{"provider":"p","model":"m"}}`,
	"agents_create":                  `{"name":"writer","role_summary":"r","provider":"p","model":"m","harness":"h","instructions":"x"}`,
	"agents_save_common":             `{"text":"x"}`,
	"agents_save_project":            `{"project":"p","text":"x"}`,
	"environments_save":              `{"project":"shop","input":{"base":1}}`,
	"environments_pin_image":         `{"project":"shop","image":"r"}`,
	"projects_save_settings":         `{"project":"p","settings":{"Goals":"g","MaxAgents":1,"WIPLimit":1}}`,
	"limits_save_run":                `{"minutes":30,"hours":4}`,
	"limits_save_build":              `{"minutes":30,"memory":"4g","cpus":2,"pids":512,"disk_gib":10}`,
	"limits_save_limit":              `{"key":"k","value":"1"}`,
	"limits_pause":                   `{}`,
	"schedules_list":                 `{}`,
	"schedules_create":               `{"name":"Weekly updates","prompt":"Check.","schedule":"weekly on monday at 07:00"}`,
	"schedules_update":               `{"id":3,"name":"Weekly updates","prompt":"Check.","schedule":"daily at 06:30","enabled":false}`,
	"schedules_remove":               `{"id":3}`,
	"limits_resume":                  `{}`, "never_alone_save": `{"text":"spend money\npublish"}`, "never_alone_get": `{}`,
	"providers_add":          `{"module":"m"}`,
	"providers_check":        `{"name":"p"}`,
	"providers_set_enabled":  `{"name":"p","on":false}`,
	"providers_remove":       `{"name":"p"}`,
	"providers_add_models":   `{"name":"p","models":[{"id":"m"}]}`,
	"providers_change_model": `{"name":"p","change":{"action":"enable","model":"m"}}`,
	"tool_servers_save":      `{"server":{"Name":"t","Transport":"http","URL":"http://x"},"new":true}`,
	"tool_servers_remove":    `{"name":"t"}`,
	"tool_servers_check":     `{"name":"t"}`,
	"skill_sources_add":      `{"name":"s","url":"https://x/y.git"}`,
	"skill_sources_fetch":    `{"name":"s"}`,
	"skill_sources_probe":    `{"name":"s"}`,
	"skills_get":             `{"name":"s/review"}`,
	"skills_list":            `{}`,
	"skills_save":            `{"name":"shop-rules","text":"t"}`,
	"skill_sources_remove":   `{"name":"s"}`,
	"memory_connect":         `{}`,
	"environments_get_image": `{"project":"shop"}`, "environments_build_image": `{"project":"shop","recipe":{"Base":0}}`,
	"environments_get": `{"project":"shop"}`, "agents_get": `{"agent":"engineer"}`, "agents_get_common": `{}`, "agents_get_project": `{"project":"shop"}`,
	"cards_edit": `{"card":"SHOP-1","title":"t","body":"b"}`, "cards_set_priority": `{"card":"SHOP-1","priority":"high"}`, "cards_set_steps": `{"card":"SHOP-1","off":[],"reason":"r"}`, "cards_set_list": `{"card":"SHOP-1","list":"later"}`,
	"cards_close": `{"card":"SHOP-1","why":"unwanted"}`, "cards_reopen": `{"card":"SHOP-1"}`,
	"cards_add_criteria": `{"card":"SHOP-1","criteria":["one"]}`, "cards_edit_criterion": `{"card":"SHOP-1","id":"A1","text":"two"}`, "cards_delete_criterion": `{"card":"SHOP-1","id":"A1"}`,
	"projects_set_order": `{"project":"shop","cards":["SHOP-1"]}`,
	"projects_set_wait":  `{"project":"shop","card":"SHOP-2","after":"SHOP-1"}`,
	"moves_move":         `{"card":"SHOP-1","stage":"build","reason":"r"}`, "moves_block": `{"card":"SHOP-1","reason":"r"}`, "moves_unblock": `{"card":"SHOP-1","reason":"r"}`, "moves_rerun": `{"card":"SHOP-1","reason":"r"}`,
	"setup_templates": `{}`, "setup_create_project": `{"slug":"newshop","prefix":"NS","workflow":"software","kind":"software"}`, "setup_code_hosts": `{}`, "setup_repos": `{"host":"forge"}`,
	"setup_pick_repo": `{"project":"shop","host":"forge","repo":"o/shop"}`, "setup_create_repo": `{"project":"shop","host":"forge"}`,
	"updates_request_deploy": `{}`, "updates_deploy_status": `{}`, "updates_rebuild_image": `{"project":"shop"}`, "updates_image_builds": `{"project":"shop"}`,
	"projects_get_settings": `{"project":"shop"}`, "workflows_get": `{"slug":"w"}`, "workflows_of_project": `{"project":"shop"}`, "tool_servers_get": `{"name":"ci"}`, "tool_servers_list": `{}`, "limits_get": `{}`,
}

func allClasses() (out []string) {
	for _, c := range config.DeputyClasses {
		out = append(out, c.Name)
	}
	return
}

// A class that is switched off refuses with words that name the switch, and calls no service and sends no ping: for every action of the registry.
func TestASwitchedOffClassRefusesAndCallsNoService(t *testing.T) {
	r := &rec{}
	g, pings, _ := gateway(r)
	for _, a := range g.Actions {
		if a.Class == actions.ClassMoves { // no switch: the workflow decides (moves_test.go)
			continue
		}
		_, err := g.Do(context.Background(), deputy, a.Name, json.RawMessage(sample[a.Name]))
		var ref contract.Refusal
		if !errors.As(err, &ref) || !strings.Contains(ref.Text, "deputy_may_"+a.Class+" is off") || !strings.Contains(ref.Text, "/settings/deputy") {
			t.Errorf("%s with its switch off: %v", a.Name, err)
		}
	}
	if len(r.calls) != 0 || len(*pings) != 0 {
		t.Errorf("a refused action called %v and pinged %v", r.calls, *pings)
	}
	// one class on does not open another
	r2 := &rec{}
	g2, _, _ := gateway(r2, "workflows")
	if _, err := g2.Do(context.Background(), deputy, "limits_pause", json.RawMessage(`{}`)); err == nil || len(r2.calls) != 0 {
		t.Errorf("workflows on opened limits: %v %v", err, r2.calls)
	}
}

// An action that is not in the registry is refused, switches on or off.
func TestAnUnknownActionIsRefused(t *testing.T) {
	r := &rec{}
	g, pings, _ := gateway(r, allClasses()...)
	for _, name := range []string{"", "deploy", "update_paranoia", "merge", "providers_set_key", "credentials_set", "settings_set_unattended_oauth", "workflows_delete", "../workflows_save", "WORKFLOWS_SAVE"} {
		_, err := g.Do(context.Background(), deputy, name, json.RawMessage(`{}`))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 404 || !strings.Contains(ref.Text, "no action") {
			t.Errorf("action %q: %v", name, err)
		}
	}
	if len(r.calls) != 0 || len(*pings) != 0 {
		t.Errorf("called %v pinged %v", r.calls, *pings)
	}
}

// With its switch on, every action calls exactly the one service method it names, as the deputy-owner, and pings the owner once with the action in the title.
func TestEveryActionCallsItsOneMethodAsTheDeputyAndPingsOnce(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	if len(g.Actions) != len(sample) {
		t.Fatalf("%d actions, %d samples", len(g.Actions), len(sample))
	}
	for _, a := range g.Actions {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		out, err := g.Do(contract.WithOwnerAsked(context.Background()), deputy, a.Name, json.RawMessage(sample[a.Name]))
		if err != nil {
			t.Errorf("%s: %v", a.Name, err)
			continue
		}
		if !slices.Contains(r.calls, a.Calls) { // the policy may read first (Find, Get), and environments_get reads the servers' names
			t.Errorf("%s called %v, registry says %s", a.Name, r.calls, a.Calls)
		}
		for _, c := range r.calls {
			if c == a.Calls {
				continue
			}
			if c != "environments.Find" && c != "environments.CardLessTools" && c != "toolservers.Get" && c != "toolservers.List" && c != "projects.Page" && c != "workflows.Workflow" && c != "agents.Agent" && c != "cards.BacklogProject" && c != "skillsources.Get" && c != "moves.CardProject" {
				t.Errorf("%s called %s besides its own method", a.Name, c)
			}
		}
		if b := r.by[len(r.by)-1]; b != 0 && b != int64(deputy) {
			t.Errorf("%s acted as %d, not the deputy-owner %d", a.Name, b, deputy)
		}
		wantPings := 1
		if a.Read {
			wantPings = 0 // a read changes nothing: the owner is told of changes only
		}
		if len(*pings) != wantPings || (wantPings == 1 && !strings.HasPrefix((*pings)[0], "Deputy-owner: "+a.Name+" | ")) || strings.TrimSpace(out) == "" {
			t.Errorf("%s: pings %v answer %q", a.Name, *pings, out)
		}
	}
}

// A refusal of the service goes back as its words, with no ping; a failed ping does not undo the action or its answer.
func TestRefusalsGoBackAndAFailedPingStillSucceeds(t *testing.T) {
	r := &rec{fail: contract.Refuse(409, "Not saved: version 5 was saved meanwhile.")}
	g, pings, _ := gateway(r, "agents")
	_, err := g.Do(context.Background(), deputy, "agents_save_project", json.RawMessage(`{"project":"shop","text":"x"}`))
	if err == nil || err.Error() != "Not saved: version 5 was saved meanwhile." || len(*pings) != 0 {
		t.Errorf("err %v pings %v", err, *pings)
	}
	r = &rec{}
	g, _, _ = gateway(r, "agents")
	var logged []string
	g.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	n := 0
	g.Ping = func(context.Context, string, string) error { n++; return errors.New("ntfy is down") }
	out, err := g.Do(context.Background(), deputy, "agents_save_project", json.RawMessage(`{"project":"shop","text":"x"}`))
	if err != nil || !strings.Contains(out, "project shop") || len(r.calls) != 2 || n != 1 || len(logged) != 1 || !strings.Contains(logged[0], "ntfy is down") {
		t.Errorf("out %q err %v calls %v pings %d log %v", out, err, r.calls, n, logged)
	}
}

// The input is read strictly: a field the action does not know is refused before any service is called.
func TestAMisspeltInputIsRefused(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r, "limits")
	_, err := g.Do(context.Background(), deputy, "limits_pause", json.RawMessage(`{"pause":true}`))
	if err == nil || !strings.Contains(err.Error(), "not what it takes") || len(r.calls) != 0 {
		t.Errorf("err %v calls %v", err, r.calls)
	}
}

// Providers_add passes no key, whatever the input holds, and takes no field to carry one.
func TestProvidersAddCarriesNoKey(t *testing.T) {
	r := &rec{}
	g, _, p := gateway(r, "integrations")
	if _, err := g.Do(context.Background(), deputy, "providers_add", json.RawMessage(`{"module":"m","key":"sk-secret"}`)); err == nil || len(r.calls) != 0 {
		t.Errorf("a key was accepted: %v %v", err, r.calls)
	}
	if _, err := g.Do(context.Background(), deputy, "providers_add", json.RawMessage(`{"module":"m"}`)); err != nil || p.key != "" {
		t.Errorf("err %v key %q", err, p.key)
	}
}

// list_actions: every action with its class and whether its switch is on now.
func TestListShowsTheSwitches(t *testing.T) {
	g, _, _ := gateway(&rec{}, "limits")
	l, err := g.List(context.Background())
	if err != nil || len(l) != len(sample) {
		t.Fatalf("%v %d", err, len(l))
	}
	for _, a := range l {
		if a.Class == actions.ClassMoves { // no switch: moves_test.go
			continue
		}
		if a.On != (a.Class == "limits") || a.Switch != "deputy_may_"+a.Class || !json.Valid(a.Input) || a.Description == "" {
			t.Errorf("%+v", a)
		}
	}
}

// The registry's classes are the switches the owner's page has, but the moves', which the workflow decides; and every schema is JSON.
func TestClassesAreTheSwitchesOfThePage(t *testing.T) {
	known := map[string]bool{}
	for _, c := range config.DeputyClasses {
		known[c.Name] = true
	}
	g, _, _ := gateway(&rec{})
	for _, a := range g.Actions {
		if !known[a.Class] && a.Class != actions.ClassMoves || !json.Valid([]byte(a.Schema)) {
			t.Errorf("%s: class %q", a.Name, a.Class)
		}
	}
}

// pinned is the exact list of service methods the registry may call. A method that is registered, or only added to a service interface, fails the two tests below until it is written
// here on purpose, in a change a reviewer reads: the list is the fence, not a pattern of names.
var pinned = []string{
	"agents.Agent", "agents.Common", "agents.Create", "agents.Project", "agents.SaveCommon", "agents.SaveConfig", "agents.SaveInstructions", "agents.SaveProject",
	"cards.AddBacklogCriteria", "cards.BacklogProject", "cards.Close", "cards.DeleteBacklogCriterion", "cards.EditBacklog", "cards.EditBacklogCriterion", "cards.Reopen", "cards.SetList", "cards.SetPriorityBacklog", "cards.SetSteps", "codehosts.CreateRepoForProject", "codehosts.List", "codehosts.PickForProject", "codehosts.Repos",
	"deploy.Request", "deploy.RequestMemory", "deploy.Source", "deploy.StatusWords", "images.Builds", "images.Rebuild", "images.Recipe", "images.SaveAndBuild", "provision.Create", "provision.Templates",
	"environments.CardLessTools", "environments.Find", "environments.PinImage", "environments.Save",
	"orders.SaveOrderOf", "orders.SetWaitOf", "projects.Page", "projects.SaveSettings",
	"providers.Add", "providers.AddModels", "providers.ChangeModel", "providers.Check", "providers.Remove", "providers.SetEnabled",
	"schedules.Create", "schedules.List", "schedules.Remove", "schedules.Update",
	"settings.Limits", "settings.SaveBuildLimits", "settings.SaveLimit", "settings.SaveRunLimits", "settings.SetPaused",
	"moves.Block", "moves.CardProject", "moves.Move", "moves.Rerun", "moves.Unblock",
	"skills.Save",
	"skillsources.Add", "skillsources.Fetch", "skillsources.Get", "skillsources.List", "skillsources.Probe", "skillsources.Remove", "skillsources.Skill",
	"toolservers.Check", "toolservers.Get", "toolservers.List", "toolservers.Remove", "toolservers.Save",
	"workflows.New", "workflows.ProjectWorkflow", "workflows.Workflow", "workflows.Restore", "workflows.Save", "workflows.SaveMoves", "workflows.UpdateFromTemplate", "workflows.VersionGraph",
}

// policyReads are the pinned methods that only the policy (PolicyOf), the widening comparison (VersionGraph) and an update's confirmation lines (deploy.Source) call, as no action does.
var policyReads = []string{"environments.CardLessTools", "cards.BacklogProject", "moves.CardProject", "workflows.VersionGraph", "skillsources.Get", "deploy.Source"}

// The registry calls exactly the pinned methods, and the service interfaces it is given hold exactly those: no deploy, merge, credential, token, SetKey, SetUnattendedOAuth or
// SetDeputyMay is there, because none is on the list.
func TestTheRegistryCallsExactlyThePinnedMethods(t *testing.T) {
	g, _, _ := gateway(&rec{})
	got := map[string]bool{}
	for _, a := range g.Actions {
		got[a.Calls] = true
	}
	var reg, ifc []string
	for c := range got {
		reg = append(reg, c)
	}
	st := reflect.TypeOf(actions.Services{})
	for i := 0; i < st.NumField(); i++ {
		f := st.Field(i)
		if f.Type.Kind() != reflect.Interface {
			t.Errorf("%s is not an interface of methods", f.Name)
			continue
		}
		for j := 0; j < f.Type.NumMethod(); j++ {
			ifc = append(ifc, strings.ToLower(f.Name)+"."+f.Type.Method(j).Name)
		}
	}
	want := append([]string(nil), pinned...)
	sort.Strings(want)
	sort.Strings(reg)
	sort.Strings(ifc)
	var byAction []string // the policy's own reads are pinned too, but no action calls them
	for _, m := range want {
		if !slices.Contains(policyReads, m) {
			byAction = append(byAction, m)
		}
	}
	if !reflect.DeepEqual(reg, byAction) {
		t.Errorf("the registry calls\n%v\nthe pinned list less the policy's reads is\n%v", reg, byAction)
	}
	if !reflect.DeepEqual(ifc, want) {
		t.Errorf("the service interfaces hold\n%v\nthe pinned list is\n%v", ifc, want)
	}
}

// An environment saved by name says its name and points at its own page, not at an empty project.
func TestAnEnvironmentSavedByNameSaysItsName(t *testing.T) {
	g, pings, _ := gateway(&rec{}, "environments")
	out, err := g.Do(context.Background(), deputy, "environments_save", json.RawMessage(`{"name":"agent-build","input":{"base":1}}`))
	if err != nil || !strings.Contains(out, "environment agent-build") || strings.Contains(out, "of  ") || len(*pings) != 1 || !strings.Contains((*pings)[0], "/integrations/defaults/agent-build") || strings.Contains((*pings)[0], "/projects//") {
		t.Errorf("out %q err %v pings %v", out, err, *pings)
	}
	out, _ = g.Do(context.Background(), deputy, "environments_save", json.RawMessage(`{"project":"shop","input":{"base":1}}`))
	if !strings.Contains(out, "project shop") || !strings.Contains((*pings)[1], "/projects/shop/container") {
		t.Errorf("out %q pings %v", out, *pings)
	}
}

// Every action declares its target (a kind and a name, from its decoded input), and ONE policy judges it before anything runs: a refusal of the policy stops the call and the ping.
func TestEveryActionDeclaresATargetAndAPolicyRefusalStopsIt(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	for _, a := range g.Actions {
		if a.Target == nil {
			t.Errorf("%s declares no target", a.Name)
			continue
		}
		tg, err := a.Target(json.RawMessage(sample[a.Name]))
		if err != nil || tg.Kind == "" || (tg.Name == "" && tg.Project == "") {
			t.Errorf("%s: target %+v err %v", a.Name, tg, err)
		}
	}
	for _, a := range g.Actions {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		var seen []actions.Target
		g.Policy = func(_ context.Context, tg actions.Target) error {
			seen = append(seen, tg)
			return contract.Refuse(403, "refused: the owner keeps that target")
		}
		_, err := g.Do(context.Background(), deputy, a.Name, json.RawMessage(sample[a.Name]))
		if err == nil || !strings.Contains(err.Error(), "the owner keeps that target") || len(r.calls) != 0 || len(*pings) != 0 || len(seen) != 1 {
			t.Errorf("%s: err %v calls %v pings %v policy asked %d times", a.Name, err, r.calls, *pings, len(seen))
		}
	}
	// no policy at all refuses everything: the gateway fails closed
	r := &rec{}
	g2, _, _ := gateway(r, allClasses()...)
	g2.Policy = nil
	if _, err := g2.Do(context.Background(), deputy, "limits_pause", json.RawMessage(`{}`)); err == nil || len(r.calls) != 0 {
		t.Errorf("a gateway without a policy ran an action: %v %v", err, r.calls)
	}
}

// The policy keeps the deputy-owner's own targets: its agent, the system project's environment (deputy-ops) and the environment templates, seeded tool servers and ones an agent owns.
func TestThePolicyKeepsTheDeputysOwnTargets(t *testing.T) {
	refused := map[string]string{
		"agents_save_config":       `{"agent":"deputy-owner","config":{"provider":"p","model":"m"}}`,
		"agents_save_instructions": `{"agent":"deputy-owner","text":"x"}`,
		"agents_create":            `{"name":"deputy-owner","instructions":"x"}`,
		"environments_save":        `{"name":"deputy-ops","input":{"base":1}}`,
		"environments_pin_image":   `{"project":"paranoia","image":"r"}`,
		"environments_get":         `{"name":"tpl"}`,
		"tool_servers_remove":      `{"name":"memory"}`,
		"tool_servers_save":        `{"server":{"Name":"deputy_t"},"new":false}`,
		"tool_servers_check":       `{"name":"deputy_t"}`,
	}
	for name, in := range refused {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, name, json.RawMessage(in))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 {
			t.Errorf("%s %s: %v", name, in, err)
		}
		for _, c := range r.calls {
			if c != "environments.Find" && c != "environments.CardLessTools" && c != "toolservers.Get" && c != "projects.Page" && c != "workflows.Workflow" && c != "cards.BacklogProject" {
				t.Errorf("%s reached %s", name, c)
			}
		}
		if len(*pings) != 0 {
			t.Errorf("%s pinged", name)
		}
	}
	// a new server that claims an owner or the seed is refused too; an ordinary project environment and server are allowed
	g, _, _ := gateway(&rec{}, allClasses()...)
	for _, in := range []string{`{"server":{"Name":"fresh","OwnerAgent":"deputy-owner"},"new":true}`, `{"server":{"Name":"fresh","Seeded":true},"new":true}`} {
		if _, err := g.Do(context.Background(), deputy, "tool_servers_save", json.RawMessage(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	for name, in := range map[string]string{"environments_save": `{"project":"shop","input":{"base":5}}`, "tool_servers_save": `{"server":{"Name":"ci"},"new":false}`} {
		if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(in)); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

// A2.8: the model provider of the deputy-owner's current version and the sources of its skills are what it runs on: every action aimed at them is refused before a service is called, and
// the same actions on any other provider or source go through.
func TestThePolicyKeepsTheProviderAndSkillSourcesTheDeputyRunsOn(t *testing.T) {
	for _, c := range []struct{ action, in string }{
		{"providers_remove", `{"name":"dprov"}`}, {"providers_set_enabled", `{"name":"dprov","on":false}`}, {"providers_check", `{"name":"dprov"}`},
		{"skill_sources_remove", `{"name":"dsrc"}`}, {"skill_sources_fetch", `{"name":"local"}`},
	} {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, c.action, json.RawMessage(c.in))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 {
			t.Errorf("%s %s: %v", c.action, c.in, err)
		}
		for _, call := range r.calls {
			if call != "agents.Agent" {
				t.Errorf("%s reached %s", c.action, call)
			}
		}
		if len(*pings) != 0 {
			t.Errorf("%s pinged", c.action)
		}
	}
	g, _, _ := gateway(&rec{}, allClasses()...)
	for _, c := range []struct{ action, in string }{{"providers_remove", `{"name":"other"}`}, {"skill_sources_remove", `{"name":"z"}`}, {"skill_sources_fetch", `{"name":"s"}`}} {
		if _, err := g.Do(context.Background(), deputy, c.action, json.RawMessage(c.in)); err != nil {
			t.Errorf("%s %s was refused: %v", c.action, c.in, err)
		}
	}
	r := &rec{failOn: map[string]error{"agents.Agent": errors.New("the database is down")}}
	g, _, _ = gateway(r, allClasses()...)
	if _, err := g.Do(context.Background(), deputy, "providers_remove", json.RawMessage(`{"name":"other"}`)); err == nil {
		t.Error("a failing read of the deputy-owner's agent let the action through")
	}
}

// The deputy agent's name in the policy is the one the product seeds.
func TestEveryReadHasItsSaveAndEverySaveItsRead(t *testing.T) {
	g, _, _ := gateway(&rec{})
	by := map[string]actions.Action{}
	for _, a := range g.Actions {
		by[a.Name] = a
	}
	for save, read := range map[string]string{
		"environments_save": "environments_get", "agents_save_instructions": "agents_get", "agents_save_config": "agents_get", "agents_save_common": "agents_get_common",
		"agents_save_project": "agents_get_project", "projects_save_settings": "projects_get_settings", "workflows_save": "workflows_get", "workflows_save_moves": "workflows_get",
		"workflows_restore": "workflows_get", "tool_servers_save": "tool_servers_get", "limits_save_run": "limits_get", "limits_save_build": "limits_get", "limits_save_limit": "limits_get",
		"schedules_update": "schedules_list", "skills_save": "skills_get",
	} {
		s, r := by[save], by[read]
		if s.Name == "" || r.Name == "" || !r.Read || s.Read || r.Class != s.Class {
			t.Errorf("%s -> %s: save %v read %v (read %v, same class %v)", save, read, s.Name != "", r.Name != "", r.Read, r.Class == s.Class)
		}
	}
	for _, a := range g.Actions {
		if strings.Contains(a.Name, "_save") && !strings.Contains(a.Description, "cleared") && !strings.Contains(a.Description, "replace") {
			t.Errorf("%s does not say that it replaces what it does not carry", a.Name)
		}
	}
}

// What a read returns is what its save takes, so the deputy-owner can read, edit and write back without zeroing a field: slots as server names, skills as the saved text, the evidence as
// its form fields, the graph with the version id it is saved over.
func TestAReadReturnsWhatItsSaveTakes(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	get := func(name, in string) string {
		out, err := g.Do(context.Background(), deputy, name, json.RawMessage(in))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	for name, want := range map[string][]string{
		"environments_get":      {`"Base": 5`, `"build": "ci"`, `"none": "(none)"`, "a.example both", `"Memory": "2g"`, `"Image": "img:1"`},
		"agents_get":            {`"Provider": "p"`, `"MaxTurns": "7"`, `"Skills": "a/b, c/d"`, `"description": "rw"`, `"Instructions": "text"`},
		"projects_get_settings": {`"MaxAgents": 2`, `"EvidenceKind": "web"`, `"EvidenceURL": "https://x.example"`, `"EvidencePages": "/a\n/b"`},
		"workflows_get":         {`"base": 99`, `"schema": 1`},
	} {
		out := get(name, sample[name])
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s lacks %s:\n%s", name, w, out)
			}
		}
	}
}

// The brakes are three classes of their own, each with its own switch and a class that never depends on the input: ordinary limits and pausing, lifting a pause, and the never-alone list.
func TestTheBrakesAreClassesOfTheirOwn(t *testing.T) {
	g, _, _ := gateway(&rec{})
	class := map[string]string{}
	for _, a := range g.Actions {
		class[a.Name] = a.Class
	}
	for name, want := range map[string]string{"limits_pause": "limits", "limits_save_limit": "limits", "limits_save_run": "limits", "limits_save_build": "limits", "limits_get": "limits",
		"limits_resume": "resume", "never_alone_save": "never_alone", "never_alone_get": "never_alone"} {
		if class[name] != want {
			t.Errorf("%s is in class %q, want %q", name, class[name], want)
		}
	}
	if _, ok := class["limits_set_paused"]; ok {
		t.Error("limits_set_paused is still an action: its class would depend on its input")
	}
	// each brake refuses while its own switch is off, whatever else is on
	for _, name := range []string{"limits_resume", "never_alone_save", "never_alone_get"} {
		var others []string
		for _, c := range allClasses() {
			if c != class[name] {
				others = append(others, c)
			}
		}
		r := &rec{}
		g, pings, _ := gateway(r, others...)
		_, err := g.Do(context.Background(), deputy, name, json.RawMessage(sample[name]))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 || !strings.Contains(ref.Text, "deputy_may_"+class[name]+" is off") || len(r.calls) != 0 || len(*pings) != 0 {
			t.Errorf("%s with only %s off: %v calls %v pings %v", name, class[name], err, r.calls, *pings)
		}
	}
	// pausing is a limits action: resume on alone does not pause, and limits on alone does not resume
	r := &rec{}
	g1, _, _ := gateway(r, "resume")
	if _, err := g1.Do(context.Background(), deputy, "limits_pause", json.RawMessage(`{}`)); err == nil || len(r.calls) != 0 {
		t.Errorf("resume on paused the factory: %v %v", err, r.calls)
	}
	g2, _, _ := gateway(r, "limits")
	if _, err := g2.Do(context.Background(), deputy, "limits_resume", json.RawMessage(`{}`)); err == nil || len(r.calls) != 0 {
		t.Errorf("limits on lifted the pause: %v %v", err, r.calls)
	}
	// with their switches on they pause and resume
	g3, _, _ := gateway(r, "limits", "resume")
	for _, n := range []string{"limits_pause", "limits_resume"} {
		if _, err := g3.Do(context.Background(), deputy, n, json.RawMessage(`{}`)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	if len(r.paused) != 2 || !r.paused[0] || r.paused[1] {
		t.Errorf("SetPaused was given %v, want [true false]", r.paused)
	}
}

// limits_save_limit refuses the never_alone key and points to its own action; never_alone_save writes that one key; the other keys still go through limits_save_limit.
func TestTheNeverAloneListHasItsOwnAction(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r, "limits")
	_, err := g.Do(context.Background(), deputy, "limits_save_limit", json.RawMessage(`{"key":"never_alone","value":""}`))
	var ref contract.Refusal
	if !errors.As(err, &ref) || !strings.Contains(ref.Text, "never_alone_save") || len(r.calls) != 0 {
		t.Errorf("err %v calls %v", err, r.calls)
	}
	if _, err := g.Do(context.Background(), deputy, "limits_save_limit", json.RawMessage(`{"key":"backoff_minutes","value":"3"}`)); err != nil || len(r.keys) != 1 || r.keys[0] != "backoff_minutes" {
		t.Errorf("an ordinary key: %v %v", err, r.keys)
	}
	r2 := &rec{}
	g2, pings, _ := gateway(r2, "never_alone")
	out, err := g2.Do(context.Background(), deputy, "never_alone_save", json.RawMessage(`{"text":"spend money\npublish"}`))
	if err != nil || len(r2.keys) != 1 || r2.keys[0] != "never_alone" || len(*pings) != 1 || !strings.Contains(out, "never-alone") {
		t.Errorf("never_alone_save: %v %v %v %q", err, r2.keys, *pings, out)
	}
	out, err = g2.Do(context.Background(), deputy, "never_alone_get", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "spend money") || strings.Contains(out, "backoff_minutes") || len(*pings) != 1 {
		t.Errorf("never_alone_get: %v %q", err, out)
	}
}

// The system project is one rule: whatever the kind of the target, one that is in the system project is refused. The deputy-owner's own role text is that project's goals.
func TestThePolicyRefusesTheSystemProjectWhateverTheKind(t *testing.T) {
	sys := map[string]string{
		"environments_get":               `{"project":"paranoia"}`,
		"environments_get_image":         `{"project":"paranoia"}`,
		"environments_build_image":       `{"project":"paranoia","recipe":{"Base":0}}`,
		"environments_save":              `{"project":"paranoia","input":{"base":1}}`,
		"environments_pin_image":         `{"project":"paranoia","image":"r"}`,
		"agents_get_project":             `{"project":"paranoia"}`,
		"agents_save_project":            `{"project":"paranoia","text":"x"}`,
		"projects_get_settings":          `{"project":"paranoia"}`,
		"projects_save_settings":         `{"project":"paranoia","settings":{"Goals":"g"}}`,
		"projects_set_order":             `{"project":"paranoia","cards":[]}`,
		"projects_set_wait":              `{"project":"paranoia","card":"PAR-2","after":"PAR-1"}`,
		"workflows_get":                  `{"slug":"ao-wf"}`,
		"workflows_of_project":           `{"project":"paranoia"}`,
		"workflows_save":                 `{"slug":"ao-wf","base":1,"graph":{"schema":1}}`,
		"workflows_save_moves":           `{"slug":"ao-wf","base":1,"role":"engineer","ticked":["a"]}`,
		"workflows_restore":              `{"slug":"ao-wf","base":2,"n":1}`,
		"workflows_update_from_template": `{"project":"paranoia","pick":"t","base":1,"template_base":2}`,
		"setup_create_project":           `{"slug":"paranoia","prefix":"NS","workflow":"software","kind":"software"}`,
		"setup_pick_repo":                `{"project":"paranoia","host":"forge","repo":"o/p"}`,
		"setup_create_repo":              `{"project":"paranoia","host":"forge"}`,
		"updates_rebuild_image":          `{"project":"paranoia"}`,
		"updates_image_builds":           `{"project":"paranoia"}`,
	}
	// the actions that cannot name a project need no row: a new workflow has no project yet
	noProject := map[string]bool{"workflows_new": true}
	g, _, _ := gateway(&rec{}, allClasses()...)
	for _, a := range g.Actions {
		tg, err := a.Target(json.RawMessage(sample[a.Name]))
		if err != nil {
			t.Fatal(err)
		}
		if (tg.Kind == actions.KindProject || tg.Kind == actions.KindWorkflow || tg.Kind == actions.KindEnvironment) && sys[a.Name] == "" && !noProject[a.Name] {
			t.Errorf("%s can take a project but has no system-project row", a.Name)
		}
	}
	for name, in := range sys {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, name, json.RawMessage(in))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 || len(*pings) != 0 {
			t.Errorf("%s %s: %v pings %v", name, in, err, *pings)
		}
		for _, c := range r.calls {
			if c != "environments.Find" && c != "environments.CardLessTools" && c != "projects.Page" && c != "workflows.Workflow" && c != "cards.BacklogProject" {
				t.Errorf("%s reached %s", name, c)
			}
		}
	}
	// an ordinary project is the DO's to change, its workflow too
	for name, in := range map[string]string{"projects_save_settings": `{"project":"shop","settings":{"Goals":"g"}}`, "agents_save_project": `{"project":"shop","text":"x"}`,
		"workflows_save": `{"slug":"shop-wf","base":1,"graph":{"schema":1}}`, "workflows_update_from_template": `{"project":"shop","pick":"t","base":1,"template_base":2}`} {
		if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(in)); err != nil {
			t.Errorf("%s on an ordinary project: %v", name, err)
		}
	}
}

// A tool server the deputy-owner's own runs reach is kept: a seeded one, an all-runs one (new, or stored), a memory server whether or not a person has edited it, an agent's own.
func TestThePolicyKeepsTheToolServersTheDeputysRunsReach(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	for _, in := range []string{
		`{"server":{"Name":"fresh","Transport":"http","AllRuns":true},"new":true}`,
		`{"server":{"Name":"fresh","Transport":"stdio","AllRuns":true},"new":true}`,
		`{"server":{"Name":"memo2","Transport":"http"},"new":false}`,
	} {
		if _, err := g.Do(context.Background(), deputy, "tool_servers_save", json.RawMessage(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	if _, err := g.Do(context.Background(), deputy, "tool_servers_remove", json.RawMessage(`{"name":"memo2"}`)); err == nil {
		t.Error("removed an edited memory server")
	}
	if _, err := g.Do(context.Background(), deputy, "tool_servers_save", json.RawMessage(`{"server":{"Name":"ci","Transport":"http","URL":"http://x"},"new":false}`)); err != nil {
		t.Errorf("an ordinary project server was refused: %v", err)
	}
}

// The common rules are open to the deputy-owner behind the agents switch (owner decision): versioned, so a Restore undoes an edit, and each edit pings the owner. Its own agent stays refused.
func TestThePolicyAllowsTheCommonRules(t *testing.T) {
	for name, in := range map[string]string{"agents_save_common": `{"text":"x"}`, "agents_get_common": `{}`} {
		r := &rec{}
		g, _, _ := gateway(r, "agents")
		if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(in)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	g, _, _ := gateway(&rec{}, allClasses()...)
	if _, err := g.Do(context.Background(), deputy, "agents_save_instructions", json.RawMessage(`{"agent":"deputy-owner","text":"x"}`)); err == nil {
		t.Error("the deputy-owner's own agent was allowed")
	}
}

// What the policy refuses to read is said in the read's description, and the page words say what the policy does.
func TestTheWordsSayWhatThePolicyDoes(t *testing.T) {
	g, _, _ := gateway(&rec{})
	for _, a := range g.Actions {
		switch a.Name {
		case "agents_get", "environments_get", "agents_get_project", "projects_get_settings":
			if !strings.Contains(a.Description, "refused") {
				t.Errorf("%s does not say what it refuses: %s", a.Name, a.Description)
			}
		}
	}
	for _, c := range config.DeputyClasses {
		switch c.Name {
		case "environments":
			if strings.Contains(c.Words, "templates") || !strings.Contains(c.Except, "system project's environment") || !strings.Contains(c.Except, "templates") {
				t.Errorf("environments words: %s / %s", c.Words, c.Except)
			}
		case "agents":
			if !strings.Contains(c.Words, "except the deputy-owner") || strings.Contains(c.Except, "common") || !strings.Contains(c.Except, "system project") {
				t.Errorf("agents words: %s / %s", c.Words, c.Except)
			}
		case "integrations":
			if !strings.Contains(c.Except, "system environment") || !strings.Contains(c.Except, "scoped to the system project") || !strings.Contains(c.Except, "model provider") || !strings.Contains(c.Except, "skill sources") {
				t.Errorf("integrations except: %s", c.Except)
			}
		case "projects":
			if !strings.Contains(c.Except, "system project") {
				t.Errorf("projects except: %s", c.Except)
			}
		case "resume":
			if c.Title == "Lift a pause" {
				t.Errorf("the title still reads %q", c.Title)
			}
		}
	}
}

// The tool servers the deputy-owner's runs reach are decided by the code that gives runs their servers (environment.Compose) over the system project's environment, not by a guess from the row.
func TestThePolicyKeepsWhatTheSystemEnvironmentGrants(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	for _, c := range []struct{ action, in, why string }{
		{"tool_servers_save", `{"server":{"Name":"ext","Transport":"http","URL":"http://e"},"new":false}`, "ticked in the Extra of the system environment"},
		{"tool_servers_remove", `{"name":"ext"}`, "ticked in the Extra of the system environment"},
		{"tool_servers_save", `{"server":{"Name":"slotted","Transport":"http","URL":"http://s"},"new":false}`, "the answer of a slot of the system environment"},
		{"tool_servers_remove", `{"name":"slotted"}`, "the answer of a slot of the system environment"},
		{"tool_servers_save", `{"server":{"Name":"scoped","Transport":"http","URL":"http://c"},"new":false}`, "scoped to the system project"},
		{"tool_servers_remove", `{"name":"scoped"}`, "scoped to the system project"},
		{"tool_servers_save", `{"server":{"Name":"fresh","Transport":"http","Scope":{"ProjectID":1,"Project":"paranoia"}},"new":true}`, "a new server scoped to the system project"},
	} {
		var ref contract.Refusal
		if _, err := g.Do(context.Background(), deputy, c.action, json.RawMessage(c.in)); !errors.As(err, &ref) || ref.Code != 403 {
			t.Errorf("%s %s (%s): %v", c.action, c.in, c.why, err)
		}
	}
	for name, in := range map[string]string{"tool_servers_save": `{"server":{"Name":"shopsrv","Transport":"http","URL":"http://shop","Scope":{"ProjectID":2,"Project":"shop"}},"new":false}`,
		"tool_servers_remove": `{"name":"shopsrv"}`, "tool_servers_check": `{"name":"ci"}`} {
		if _, err := g.Do(context.Background(), deputy, name, json.RawMessage(in)); err != nil {
			t.Errorf("an ordinary project's server: %s: %v", name, err)
		}
	}
}

// The policy asks the service for what the deputy-owner's own run is given (the card-less key of the one read) and does not build that run's inputs itself: the answer of the service
// is what it keeps, whatever the rows of the system environment say. The slot answers of the system environment are the one clause the plan does not give (the margin).
func TestThePolicyKeepsWhatTheServiceSaysTheDeputysRunIsGiven(t *testing.T) {
	r := &rec{}
	g, _, _ := gateway(r, allClasses()...)
	var ref contract.Refusal
	if _, err := g.Do(context.Background(), deputy, "tool_servers_remove", json.RawMessage(`{"name":"ext"}`)); !errors.As(err, &ref) || ref.Code != 403 {
		t.Fatalf("a server of the plan: %v", err)
	}
	asked := false
	for _, c := range r.calls {
		asked = asked || c == "environments.CardLessTools"
	}
	if !asked {
		t.Errorf("the policy did not read the plan of the deputy-owner's run: %v", r.calls)
	}
	if _, err := g.Do(context.Background(), deputy, "tool_servers_remove", json.RawMessage(`{"name":"slotted"}`)); !errors.As(err, &ref) || ref.Code != 403 {
		t.Errorf("the margin (every slot of the system environment) is not kept: %v", err)
	}
}

// The checks fail closed: a lookup that fails for any reason but "missing" refuses the action and calls nothing.
func TestThePolicyFailsClosed(t *testing.T) {
	boom := errors.New("the database is down")
	for _, c := range []struct{ method, action, in string }{
		{"workflows.Workflow", "workflows_save", `{"slug":"shop-wf","base":1,"graph":{"schema":1}}`},
		{"projects.Page", "projects_save_settings", `{"project":"shop","settings":{"Goals":"g"}}`},
		{"environments.Find", "tool_servers_remove", `{"name":"ci"}`},
		{"toolservers.Get", "tool_servers_remove", `{"name":"ci"}`},
		{"environments.CardLessTools", "tool_servers_remove", `{"name":"ci"}`}, // the plan deputyReaches reads
	} {
		r := &rec{failOn: map[string]error{c.method: boom}}
		g, pings, _ := gateway(r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, c.action, json.RawMessage(c.in))
		if err == nil || len(*pings) != 0 {
			t.Errorf("%s failing: %s was allowed (%v)", c.method, c.action, err)
		}
		for _, call := range r.calls {
			if strings.HasPrefix(call, "workflows.Save") || strings.HasPrefix(call, "projects.Save") || strings.HasPrefix(call, "toolservers.Remove") {
				t.Errorf("%s failing: %s reached %s", c.method, c.action, call)
			}
		}
	}
}

// A new workflow copied from another is judged as a target on the one it copies, as workflows_get is.
func TestANewWorkflowCopiedFromTheSystemProjectIsRefused(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	var ref contract.Refusal
	if _, err := g.Do(context.Background(), deputy, "workflows_new", json.RawMessage(`{"slug":"copy","name":"C","from":"ao-wf"}`)); !errors.As(err, &ref) || ref.Code != 403 {
		t.Errorf("a copy of the system workflow: %v", err)
	}
	for _, in := range []string{`{"slug":"copy","name":"C","from":"shop-wf"}`, `{"slug":"copy","name":"C"}`} {
		if _, err := g.Do(context.Background(), deputy, "workflows_new", json.RawMessage(in)); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
}

// The words of a class read in both states of its switch ("may X" and "may not X"): no colon, no trailing fragment.
func TestTheWordsReadInBothStates(t *testing.T) {
	for _, c := range config.DeputyClasses {
		if strings.Contains(c.Words, ":") {
			t.Errorf("%s: %q does not read after \"may\" and \"may not\"", c.Name, c.Words)
		}
	}
}

// workflows_of_project finds a project's workflow slug, which workflows_get then reads; workflows_get says so.
func TestWorkflowsOfProjectReturnsTheSlug(t *testing.T) {
	g, _, _ := gateway(&rec{}, allClasses()...)
	out, err := g.Do(context.Background(), deputy, "workflows_of_project", json.RawMessage(`{"project":"shop"}`))
	if err != nil || !strings.Contains(out, "project-shop") {
		t.Errorf("workflows_of_project: %v %q", err, out)
	}
	for _, a := range g.Actions {
		if a.Name == "workflows_get" && !strings.Contains(a.Description, "workflows_of_project") {
			t.Errorf("workflows_get does not point to workflows_of_project: %s", a.Description)
		}
	}
}

// shape pins every action's class (its switch) and whether it is a read. A new action, a removed one, a moved class or a read turned into a write fails here until the table is edited on purpose.
var shape = map[string]struct {
	class string
	read  bool
}{
	"agents_create":                  {"agents", false},
	"agents_get":                     {"agents", true},
	"agents_get_common":              {"agents", true},
	"agents_get_project":             {"agents", true},
	"agents_save_common":             {"agents", false},
	"agents_save_config":             {"agents", false},
	"agents_save_instructions":       {"agents", false},
	"agents_save_project":            {"agents", false},
	"cards_edit":                     {"cards", false},
	"cards_set_list":                 {"cards", false},
	"projects_set_order":             {"projects", false},
	"projects_set_wait":              {"projects", false},
	"cards_close":                    {"cards", false},
	"cards_reopen":                   {"cards", false},
	"cards_add_criteria":             {"cards", false},
	"cards_edit_criterion":           {"cards", false},
	"cards_delete_criterion":         {"cards", false},
	"moves_move":                     {"moves", false},
	"moves_block":                    {"moves", false},
	"moves_unblock":                  {"moves", false},
	"moves_rerun":                    {"moves", false},
	"cards_set_priority":             {"cards", false},
	"cards_set_steps":                {"cards", false},
	"setup_code_hosts":               {"setup", true},
	"setup_create_project":           {"setup", false},
	"setup_create_repo":              {"setup", false},
	"setup_pick_repo":                {"setup", false},
	"setup_repos":                    {"setup", true},
	"setup_templates":                {"setup", true},
	"updates_deploy_status":          {"updates", true},
	"updates_image_builds":           {"updates", true},
	"updates_rebuild_image":          {"updates", false},
	"updates_request_deploy":         {"updates", false},
	"environments_build_image":       {"environments", false},
	"environments_get":               {"environments", true},
	"environments_get_image":         {"environments", true},
	"environments_pin_image":         {"environments", false},
	"environments_save":              {"environments", false},
	"limits_get":                     {"limits", true},
	"limits_pause":                   {"limits", false},
	"limits_resume":                  {"resume", false},
	"limits_save_build":              {"limits", false},
	"limits_save_limit":              {"limits", false},
	"limits_save_run":                {"limits", false},
	"never_alone_get":                {"never_alone", true},
	"never_alone_save":               {"never_alone", false},
	"projects_get_settings":          {"projects", true},
	"projects_save_settings":         {"projects", false},
	"providers_add":                  {"integrations", false},
	"providers_add_models":           {"integrations", false},
	"providers_change_model":         {"integrations", false},
	"providers_check":                {"integrations", false},
	"providers_remove":               {"integrations", false},
	"providers_set_enabled":          {"integrations", false},
	"skill_sources_add":              {"integrations", false},
	"skill_sources_fetch":            {"integrations", false},
	"skill_sources_probe":            {"integrations", false},
	"skill_sources_remove":           {"integrations", false},
	"skills_get":                     {"integrations", true},
	"skills_list":                    {"integrations", true},
	"skills_save":                    {"integrations", false},
	"memory_connect":                 {"integrations", false},
	"schedules_create":               {"schedules", false},
	"schedules_list":                 {"schedules", true},
	"schedules_remove":               {"schedules", false},
	"schedules_update":               {"schedules", false},
	"tool_servers_check":             {"integrations", false},
	"tool_servers_get":               {"integrations", true},
	"tool_servers_list":              {"integrations", true},
	"tool_servers_remove":            {"integrations", false},
	"tool_servers_save":              {"integrations", false},
	"workflows_get":                  {"workflows", true},
	"workflows_new":                  {"workflows", false},
	"workflows_of_project":           {"workflows", true},
	"workflows_restore":              {"workflows", false},
	"workflows_save":                 {"workflows", false},
	"workflows_save_moves":           {"workflows", false},
	"workflows_update_from_template": {"workflows", false},
}

func TestEveryActionHasItsPinnedClassAndReadFlag(t *testing.T) {
	g, _, _ := gateway(&rec{})
	seen := map[string]bool{}
	for _, a := range g.Actions {
		seen[a.Name] = true
		want, ok := shape[a.Name]
		switch {
		case !ok:
			t.Errorf("%s (class %s, read %v) is not in the pinned table", a.Name, a.Class, a.Read)
		case a.Class != want.class || a.Read != want.read:
			t.Errorf("%s is class %s read %v, pinned %s read %v", a.Name, a.Class, a.Read, want.class, want.read)
		}
	}
	for name := range shape {
		if !seen[name] {
			t.Errorf("%s is pinned but not in the registry", name)
		}
	}
}

// A copy of the deputy-owner's agent would hand its instructions and config to a row the deputy-owner may then read and change: refused before the service is called, with no ping.
func TestAnAgentCannotBeCopiedFromTheDeputyOwner(t *testing.T) {
	r := &rec{}
	g, pings, _ := gateway(r, "agents")
	_, err := g.Do(context.Background(), deputy, "agents_create", json.RawMessage(`{"name":"clone","copy_of":"deputy-owner"}`))
	var ref contract.Refusal
	if !errors.As(err, &ref) || ref.Code != 403 || len(r.calls) != 0 || len(*pings) != 0 {
		t.Errorf("err %v calls %v pings %v", err, r.calls, *pings)
	}
	if _, err := g.Do(context.Background(), deputy, "agents_create", json.RawMessage(`{"name":"clone","copy_of":"engineer"}`)); err != nil || len(r.calls) != 1 || r.calls[0] != "agents.Create" || len(*pings) != 1 {
		t.Errorf("a copy of an ordinary agent: %v %v %v", err, r.calls, *pings)
	}
}

// The deputy-owner's own schedules: the class is off by default and refuses with the switch's name; on, create and update take the schedule text and the enabled switch and call the one
// service the owner's page calls, as the deputy-owner, with a ping; a create that does not say enabled is on, an update that does not say it is refused (it would switch it off by silence).
func TestTheSchedulesClassIsOffByDefaultAndCallsTheOwnersService(t *testing.T) {
	c, ok := config.DeputyClassByName("schedules")
	if !ok || c.Key.Default || c.Key.Name != "deputy_may_schedules" {
		t.Fatalf("class %+v %v", c, ok)
	}
	r := &rec{}
	g, pings, _ := gateway(r)
	_, err := g.Do(context.Background(), deputy, "schedules_create", json.RawMessage(sample["schedules_create"]))
	var ref contract.Refusal
	if !errors.As(err, &ref) || !strings.Contains(ref.Text, "deputy_may_schedules is off") || len(r.calls) != 0 || len(*pings) != 0 {
		t.Fatalf("off: %v calls %v pings %v", err, r.calls, *pings)
	}
	r = &rec{}
	g, pings, _ = gateway(r, "schedules")
	out, err := g.Do(context.Background(), deputy, "schedules_create", json.RawMessage(sample["schedules_create"]))
	if err != nil || !r.in.Enabled || r.in.Spec != "weekly on monday at 07:00" || r.by[0] != int64(deputy) || len(*pings) != 1 || !strings.Contains(out, "4") {
		t.Fatalf("on: %v %+v by %v pings %v out %q", err, r.in, r.by, *pings, out)
	}
	if _, err := g.Do(context.Background(), deputy, "schedules_update", json.RawMessage(sample["schedules_update"])); err != nil || r.in.Enabled || r.in.Spec != "daily at 06:30" {
		t.Errorf("update: %v %+v", err, r.in)
	}
	if _, err := g.Do(context.Background(), deputy, "schedules_update", json.RawMessage(`{"id":3,"name":"n","prompt":"p","schedule":"daily at 06:30"}`)); err == nil || !strings.Contains(err.Error(), "enabled") {
		t.Errorf("an update that does not say enabled: %v", err)
	}
	out, err = g.Do(context.Background(), deputy, "schedules_list", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "Weekly updates") || !strings.Contains(out, "2026-12-14 07:00 UTC") || !strings.Contains(out, "weekly on monday at 07:00") || !strings.Contains(out, `"enabled": true`) {
		t.Errorf("list: %v %q", err, out)
	}
	if len(*pings) != 2 { // the create and the update; the refused update and the read tell the owner nothing
		t.Errorf("pings %v", *pings)
	}
}

// The order is set only when the owner asks for it in a chat, whatever the switches say.
func TestTheOrderIsSetOnlyWhenTheOwnerAsks(t *testing.T) {
	for name, method := range map[string]string{"projects_set_order": "orders.SaveOrderOf", "projects_set_wait": "orders.SetWaitOf"} {
		r := &rec{}
		g, pings, _ := gateway(r, allClasses()...)
		_, err := g.Do(context.Background(), deputy, name, json.RawMessage(sample[name]))
		var ref contract.Refusal
		if !errors.As(err, &ref) || ref.Code != 403 || slices.Contains(r.calls, method) || len(*pings) != 0 {
			t.Errorf("%s: err %v calls %v pings %v", name, err, r.calls, *pings)
		}
	}
}
