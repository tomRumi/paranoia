package setup

// The Agents list and Create: /agents is the agents' own page (the Setup overview keeps its agents box), /agents/new makes one, blank or as a copy. The page parses the form and calls
// the service once (pkg/service/agents Create); the name rule, the model and harness checks, the version 1 and the history row are the service's.

import (
	"agent_orchestrator/pkg/domain/agents"
	"html/template"
	"net/http"
	"net/url"

	"agent_orchestrator/pkg/contract"
	agsvc "agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/web/core"
)

// newActions is the page Actions of the list: the common instructions, and for the owner the primary action.
func newActions(canEdit bool) template.HTML {
	a := `<a class="btn o" href="/agents/common" id="agents-common">Common instructions</a>`
	if canEdit {
		a += ` <a class="btn btn-primary" href="/agents/new" id="new-agent">New agent</a>`
	}
	return template.HTML(a)
}

func (s *S) agentList(w http.ResponseWriter, r *http.Request, u *core.User) {
	list, err := s.Agents.List(r.Context())
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	s.page(w, r, u, 200, "Agents", nil, "agent_list", map[string]any{"Agents": list, "Actions": newActions(u.CanDecide())})
}

func (s *S) agentNew(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can change the setup.", http.StatusForbidden)
		return
	}
	s.showNew(w, r, u, 200, "", "")
}

// showNew draws the form; after a refusal it keeps what was typed.
func (s *S) showNew(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, _ string) {
	data, err := s.newForm(r)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	data["Refusal"] = refusal
	s.page(w, r, u, status, "New agent", []core.Crumb{{Label: "New agent"}}, "agent_new", data)
}

// newForm is what the form offers: the enabled providers, the first one picked unless the form has a provider; its models and the harness that works with it; the move roles; the agents to copy.
func (s *S) newForm(r *http.Request) (map[string]any, error) {
	f, ctx := r.PostForm, r.Context()
	ch, err := s.Agents.Choose(ctx, "", "", false)
	if err != nil {
		return nil, err
	}
	provider := f.Get("provider")
	if provider == "" && len(ch.Providers) > 0 {
		provider = ch.Providers[0].Name
	}
	if ch, err = s.Agents.Choose(ctx, provider, f.Get("harness"), !f.Has("harness")); err != nil {
		return nil, err
	}
	roles, err := s.Agents.MoveRoles(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.Agents.List(ctx)
	if err != nil {
		return nil, err
	}
	var provs, rs, copies []opt
	for _, p := range ch.Providers {
		provs = append(provs, opt{p.Name, p.Name + " (" + p.Auth + ")", p.Name == provider})
	}
	for _, x := range roles {
		rs = append(rs, opt{x, x, x == f.Get("move_role")})
	}
	for _, a := range list {
		copies = append(copies, opt{a.Name, "Copy of " + a.Name, a.Name == f.Get("copy_of")})
	}
	maxName := agents.MaxName
	if s.Memory != nil {
		maxName = s.Memory.NameLimit(ctx, maxName)
	}
	return map[string]any{"MaxName": maxName, "Name": f.Get("name"), "Summary": f.Get("role_summary"), "Roles": rs, "Copies": copies, "Providers": provs, "Instructions": f.Get("instructions"),
		"Fields": modelFields{Provider: provider, Model: f.Get("model"), Models: ch.Models, Harnesses: harnessOpts(ch.Harnesses)}}, nil
}

// newModels is the model and harness part of the form for the provider just picked.
func (s *S) newModels(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	ch, err := s.Agents.Choose(r.Context(), q.Get("provider"), q.Get("harness"), true)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	s.Core.Plain(w, 200, s.render("new_models", modelFields{Provider: q.Get("provider"), Model: q.Get("model"), Models: ch.Models, Harnesses: harnessOpts(ch.Harnesses)}))
}

func (s *S) agentCreate(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		f := r.PostForm
		in := agsvc.NewAgent{Name: f.Get("name"), RoleSummary: f.Get("role_summary"), MoveRole: f.Get("move_role"), CopyOf: f.Get("copy_of"),
			Provider: f.Get("provider"), Model: f.Get("model"), Harness: f.Get("harness"), Instructions: f.Get("instructions")}
		n, err := s.Agents.Create(r.Context(), contract.ActorID(u.ID), in)
		s.after(w, r, u, err, n, "/agents/"+url.PathEscape(in.Name)+"/config", s.showNew)
	})(w, r, u)
}
