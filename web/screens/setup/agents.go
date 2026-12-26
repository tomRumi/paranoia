package setup

// Agents: the instructions and the Config of an agent, each save a new version. The page parses the form, calls the service (pkg/service/agents: every rule, the history row and the actor
// are its) and draws; it holds no SQL.

import (
	"agent_orchestrator/pkg/provision"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	agsvc "agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/web/core"
)

func (s *S) instrPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showInstr(w, r, u, 200, "", "")
}

// versionRows are a version list as the templates draw it.
func versionRows(vs []agents.VersionRow) (out []versionRow) {
	for _, v := range vs {
		out = append(out, versionRow(v))
	}
	return out
}

// isDefaultText says whether the version numbered cur in vs was written by the seed (the actor system): the text that ships with Paranoia, not the owner's. The seed replaces only its
// own text (pkg/seed), so once the owner saves a version it is theirs.
func isDefaultText(vs []agents.VersionRow, cur int) bool {
	for _, v := range vs {
		if v.Version == cur {
			return v.Who == "system"
		}
	}
	return false
}

// agentOr404 loads the agent the path names: a missing one is a missing page, a database that does not answer a 503.
func (s *S) agentOr404(w http.ResponseWriter, r *http.Request) (agents.Version, []agents.VersionRow, bool) {
	v, vs, err := s.Agents.Agent(r.Context(), r.PathValue("name"))
	if notFound(err) {
		http.NotFound(w, r)
	} else if err != nil {
		http.Error(w, "database is not answering", 503)
	}
	return v, vs, err == nil
}

// memoryMake makes the memory tokens that are missing: those a save could not make because the memory service did not answer.
func (s *S) memoryMake(w http.ResponseWriter, r *http.Request, u *core.User) {
	if s.Memory == nil || !core.SameOrigin(r) {
		http.Error(w, "Memory tokens are made from this site, on an instance with a broker.", http.StatusForbidden)
		return
	}
	if _, _, found := s.agentOr404(w, r); !found {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.Memory.Complete(ctx); err != nil {
		slog.Warn("memory tokens are still missing", "error", err)
		s.showConfig(w, r, u, http.StatusBadGateway, "Not every memory token could be made: the memory service or the vault did not answer. Nothing else changed; try again once it answers.", "")
		return
	}
	http.Redirect(w, r, "/agents/"+r.PathValue("name")+"/config", http.StatusSeeOther)
}

func (s *S) showInstr(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	name := r.PathValue("name")
	v, vs, found := s.agentOr404(w, r)
	if !found {
		return
	}
	text := v.Instructions
	if refusal != "" {
		text = r.PostForm.Get("instructions")
	}
	s.page(w, r, u, status, name+" instructions", []core.Crumb{{Label: name}, {Label: "Instructions"}}, "agent_instructions", map[string]any{"Name": name, "Tab": "instructions", "Current": v.Version, "Text": text, "Version": v.Version, "Versions": versionRows(vs), "Refusal": refusal, "Ok": ok, "Default": isDefaultText(vs, v.Version)})
}

func (s *S) instrSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		n, err := s.Agents.SaveInstructions(r.Context(), contract.ActorID(u.ID), r.PathValue("name"), r.PostForm.Get("instructions"))
		s.after(w, r, u, err, n, "/agents/"+r.PathValue("name")+"/instructions", s.showInstr)
	})(w, r, u)
}

func (s *S) configPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showConfig(w, r, u, 200, "", "")
}

func (s *S) showConfig(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	name := r.PathValue("name")
	v, vs, found := s.agentOr404(w, r)
	if !found {
		return
	}
	saved := v                                       // as stored: a refused save overwrites v with what was posted
	if refusal != "" && r.PostForm.Has("open_web") { // a refused save of the switches: show them as they were posted
		on := func(k string) bool { return slices.Contains(r.PostForm[k], "on") }
		v.OpenWeb, v.AcceptTokenExposure, v.NoToolServers, v.Browser = on("open_web"), on("accept_token_exposure"), on("no_tool_servers"), on("browser")
	} else if refusal != "" { // show what was typed
		v.Provider, v.Model, v.Effort, v.Harness = r.PostForm.Get("provider"), r.PostForm.Get("model"), r.PostForm.Get("effort"), r.PostForm.Get("harness")
		v.SubagentModel = r.PostForm.Get("subagent_model")
		if sk, err := agents.ParseSkills(r.PostForm.Get("skills")); err == nil {
			v.Skills = sk
		}
		v.MaxTurns, _ = strconv.Atoi(r.PostForm.Get("max_turns"))
		v.Permissions = permsForm(r.PostForm).Apply(v.Permissions)
	}
	ch, err := s.Agents.Choose(r.Context(), v.Provider, v.Harness, false)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	var provs, efforts []opt
	for _, p := range ch.Providers {
		provs = append(provs, opt{p.Name, p.Name + " (" + p.Auth + ")", p.Name == v.Provider})
	}
	for _, e := range agents.Efforts {
		efforts = append(efforts, opt{e, e, e == v.Effort})
	}
	fields := modelFields{Name: name, Provider: v.Provider, Model: v.Choice(), Sub: v.SubagentModel, Models: ch.Models, Harnesses: harnessOpts(ch.Harnesses), CanEdit: u.CanDecide()}.holding(saved)
	exposable, err := s.Agents.TokenInContainer(r.Context(), saved.ProviderID)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	var lacks []provision.Fix
	lacksUnread := false
	if s.Memory != nil {
		lacks, err = s.Memory.AgentLacks(r.Context(), name)
		lacksUnread = err != nil
	}
	lackButton := lacksUnread
	for _, l := range lacks {
		lackButton = lackButton || l.Button
	}
	s.page(w, r, u, status, name+" settings", []core.Crumb{{Label: name}, {Label: "Settings"}}, "agent_config", map[string]any{"Name": name, "Lacks": lacks, "LacksUnread": lacksUnread, "LackButton": lackButton, "ChatEnv": s.Agents.ChatEnv(r.Context()), "V": v, "Tab": "settings", "Current": saved.Version, "Exposable": exposable, "Providers": provs, "PermFields": permRows(v.Permissions, false), "PermActions": permRows(v.Permissions, true), "SubmitLabel": contract.SubmitLabel, "ToolTexts": toolTexts(v.Permissions), "GradeLine": gradeLine(v.Permissions), "Fields": fields, "Efforts": efforts, "Versions": versionRows(vs), "Refusal": refusal, "Ok": ok})
}

// modelFields is the Model and Subagent model selects: the models of ONE provider (the service's Choose). The page draws them, and the provider select redraws them when it changes (configModels).
type modelFields struct {
	Name, Provider, Model, Sub string
	Models                     []string
	Harnesses                  []opt // the proven harnesses; the one picked is the one the provider's sign-in works with (agents.PickHarness)
	CanEdit                    bool
	Kept, KeptSub              string // the model and subagent model the agent holds on this provider: listed also when older than the newest of their family
}

// holding marks what the saved version v holds, when the fields are of its provider.
func (m modelFields) holding(v agents.Version) modelFields {
	if m.Provider != v.Provider {
		return m
	}
	m.KeptSub = v.SubagentModel
	if v.ModelFamily == "" {
		m.Kept = v.Model
	}
	return m
}

// List and SubList are the model ids of the two selects: the newest of each family and the one held (agents.Newest).
func (m modelFields) List() []opt    { return listed(m.Models, m.Kept, m.Model) }
func (m modelFields) SubList() []opt { return listed(m.Models, m.KeptSub, m.Sub) }

func listed(offered []string, kept, on string) (out []opt) {
	for _, x := range agents.Newest(offered, kept) {
		label := x.ID
		if x.Older {
			label += " (older)"
		}
		out = append(out, opt{Value: x.ID, Label: label, On: x.ID == on})
	}
	return out
}

// Latest is the "Latest <family>" choices above the model ids: one for each family with a model switched on, and the one the agent holds even when its family has none, so that a save
// never swaps it for another model unnoticed.
func (m modelFields) Latest() (out []opt) {
	families := agents.Families(m.Models)
	if _, f := agents.ParseChoice(m.Model); f != "" && !slices.Contains(families, f) {
		families = append(families, f)
	}
	for _, f := range families {
		now := "none switched on"
		if id := agents.LatestModel(f, m.Models); id != "" {
			now = "now " + id
		}
		v := agents.LatestChoice(f)
		out = append(out, opt{Value: v, Label: agents.LatestName(f) + " (" + now + ")", On: v == m.Model})
	}
	return out
}

// harnessOpts are the proven harnesses in plain words: the harness and its version (what it signs in with is on Setup).
func harnessOpts(hs []agents.HarnessOpt) (out []opt) {
	for _, x := range hs {
		out = append(out, opt{x.Name, x.Name + " " + x.Version, x.On})
	}
	return out
}

func (s *S) configModels(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	ch, err := s.Agents.Choose(r.Context(), q.Get("provider"), q.Get("harness"), true)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	saved, _, found := s.agentOr404(w, r)
	if !found {
		return
	}
	model := q.Get("model")
	// a "Latest" picked on the provider chosen before, with no such model here, is not carried over: only the one the agent holds on this provider stays listed
	if _, f := agents.ParseChoice(model); f != "" && agents.LatestModel(f, ch.Models) == "" && (saved.Provider != q.Get("provider") || saved.ModelFamily != f) {
		model = ""
	}
	s.Core.Plain(w, 200, s.render("agent_models", modelFields{Name: r.PathValue("name"), Provider: q.Get("provider"), Model: model, Sub: q.Get("subagent_model"), Models: ch.Models, Harnesses: harnessOpts(ch.Harnesses), CanEdit: u.CanDecide()}.holding(saved)))
}

func (s *S) configSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		f := r.PostForm
		in := agsvc.Config{Provider: f.Get("provider"), Model: f.Get("model"), Effort: f.Get("effort"), Harness: f.Get("harness"), SubagentModel: f.Get("subagent_model"), MaxTurns: f.Get("max_turns"), Perms: permsForm(f)}
		if f.Has("skills") { // a save that does not post the field keeps the skills (the older forms and scripts do not)
			sk := f.Get("skills")
			in.Skills = &sk
		}
		n, err := s.Agents.SaveConfig(r.Context(), contract.ActorID(u.ID), r.PathValue("name"), in)
		s.after(w, r, u, err, n, "/agents/"+r.PathValue("name")+"/config", s.showConfig)
	})(w, r, u)
}

// reachSave saves the agent's four switches of reach (open web, accepting the token exposure, no tool servers, the browser sandbox profile) as its next version: the owner only, and a form of its own so that no Config
// save and no gateway action can move them. Each checkbox is posted with a hidden "off" before it, so an unchecked box is posted as off.
func (s *S) reachSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		on := func(k string) bool { return slices.Contains(r.PostForm[k], "on") }
		n, err := s.Agents.SaveReach(r.Context(), contract.ActorID(u.ID), r.PathValue("name"), agsvc.Reach{OpenWeb: on("open_web"), AcceptTokenExposure: on("accept_token_exposure"), NoToolServers: on("no_tool_servers"), Browser: on("browser")})
		s.after(w, r, u, err, n, "/agents/"+r.PathValue("name")+"/config", s.showConfig)
	})(w, r, u)
}

// permRow is one row of the permission matrix as the Config form draws it: a field (ro or rw) or an action (on or off), with the factory tools it serves.
type permRow struct {
	Key, Label, Tools string
	Action, On        bool // Action: an on/off row; On: it is on (an action) or rw (a field)
}

// permTools: what a row serves where it is not the tool of the row's own name.
var permTools = map[string]string{"description": "write_scope", "criteria_text": "add_criterion, edit_criterion, delete_criterion", "criteria_grades": "submit_result criteria", contract.AnyProject: "create_card project"}

// permRows are the matrix's rows of one table: the fields (ro or rw), or the actions (on or off), in the order of contract.PermFields and PermActions.
func permRows(p contract.Perms, actions bool) []permRow {
	var rows []permRow
	if !actions {
		for _, f := range contract.PermFields {
			rows = append(rows, permRow{Key: f, Label: contract.PermLabels[f], Tools: permTools[f], On: p.Rw(f)})
		}
		return rows
	}
	for _, a := range contract.PermActions {
		tools := a
		if t, ok := permTools[a]; ok {
			tools = t
		}
		rows = append(rows, permRow{Key: a, Label: contract.PermLabels[a], Tools: tools, Action: true, On: p.Actions[a]})
	}
	return rows
}

// toolText is what one granted factory tool says to the agent: the description in its tool list (pkg/broker) and its line in /inbox/ready.md (contract.FactoryLine).
type toolText struct{ Name, Desc, Line string }

// toolTexts are the texts of the tools this version's matrix grants (contract.Perms.Tools), so the owner reads what the agent reads.
func toolTexts(p contract.Perms) (out []toolText) {
	for _, t := range p.Tools() {
		out = append(out, toolText{t, broker.FactoryToolDesc(t), contract.FactoryLine[t]})
	}
	return out
}

func gradeLine(p contract.Perms) string {
	if p.Grades() {
		return contract.GradeLine
	}
	return ""
}

// permsForm is the matrix as the Config form posted it (field.<name> and action.<name>); the service reads it over the agent's current one (agents.PermsForm.Apply).
func permsForm(f url.Values) agents.PermsForm {
	p := agents.PermsForm{Fields: map[string]string{}, Actions: map[string][]string{}}
	for _, k := range contract.PermFields {
		if v, ok := f["field."+k]; ok && len(v) > 0 {
			p.Fields[k] = v[0]
		}
	}
	for _, k := range contract.PermActions {
		if v, ok := f["action."+k]; ok {
			p.Actions[k] = slices.Clone(v)
		}
	}
	return p
}
