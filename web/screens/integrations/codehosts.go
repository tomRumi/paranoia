package integrations

// Resources → Code hosts (design v3 M3 §5.4): the one place a code host (a Forgejo, GitHub: each kind is an installed module that describes itself) is registered with its bot token, checked, given a new token and removed;
// and the project's pick of a host and a repository (/projects/<slug>/code-host), which the project's Settings links to.

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

const hostsPath = "/integrations/code-hosts"

// hostVM is one host's card.
type hostVM struct {
	Name, Module, Kind, WebURL, APIURL, Bot string
	Bundled, HasToken, CanCreate            bool
	TokenWords, Scopes, Webhook             string
	Check                                   checkVM
	Projects                                []useVM
}

// hostOf is a host's card; mods is the module registry's listing, which names the host's kind (domain.KindOf).
func hostOf(h domain.CodeHost, mods []domain.CodeHostModule) hostVM {
	kind := domain.KindOf(mods, h)
	v := hostVM{Name: h.Name, Module: h.Module, Kind: kind, WebURL: h.WebURL, APIURL: h.APIURL, Bot: h.Bot, Bundled: h.Bundled, HasToken: h.Token != nil}
	for _, m := range mods {
		if m.Name == h.Module && m.Err == "" && m.Offers("repo_create") {
			v.CanCreate = true // the module can make a repository: the pages offer Create
		}
	}
	switch {
	case h.Token == nil:
		v.TokenWords = "none yet: set one"
	case h.Token.Value.Version == 0:
		v.TokenWords = "no value yet (or the vault did not say)"
	default: // the credential's place in the vault is not the owner's to read: its version and day say what is held
		v.TokenWords = "set, version " + strconv.Itoa(h.Token.Value.Version)
		if !h.Token.Value.UpdatedAt.IsZero() {
			v.TokenWords += ", written " + h.Token.Value.UpdatedAt.UTC().Format("2006-01-02")
		}
	}
	switch {
	case h.LastCheck.At.IsZero():
		v.Scopes = "not checked yet"
	case h.Scopes == nil:
		v.Scopes = "not readable (a fine-grained token): checked per repository"
	case len(h.Scopes) == 0:
		v.Scopes = "none proven"
	default:
		v.Scopes = strings.Join(h.Scopes, ", ") + "; write:repository and write:user are checked when a project picks or makes a repository"
	}
	v.Check = checkOf(domain.KindCodeHost, h.Name, h.LastCheck)
	if len(h.Hooked) > 0 {
		v.Webhook = kind + " calls Paranoia when CI ends, for " + strings.Join(h.Hooked, ", ") + "; other projects on it are poll-only (their Settings say why)."
	} else {
		v.Webhook = "No webhook: CI results are noticed on the engine's next look. A webhook is made when a project picks a repository the bot is an admin of."
	}
	for _, p := range h.Projects {
		v.Projects = append(v.Projects, useVM{p.Name, p.Href})
	}
	return v
}

// moduleOpt is one installed code host module the register form offers, described by its own manifest (host_config).
type moduleOpt struct {
	Name, Kind, TokenHelp, DefaultURL, DefaultAPI string
	Test                                          bool
}

func hostModuleOf(m domain.CodeHostModule) moduleOpt {
	o := moduleOpt{Name: m.Name, Kind: m.HostConfig.Kind(m.Name), TokenHelp: m.HostConfig.TokenHelp, DefaultURL: m.HostConfig.DefaultWebURL, Test: m.Test}
	if o.TokenHelp == "" {
		o.TokenHelp = "A token of the bot account that may push to the repositories its projects use."
	}
	if o.DefaultURL != "" {
		o.DefaultAPI = m.HostConfig.APIURLFor(strings.TrimRight(o.DefaultURL, "/"))
	}
	return o
}

func (s *S) hostsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	data := map[string]any{"Done": map[string]string{"registered": "Code host registered.", "removed": "Code host removed, with its bot token and the token's vault entry.", "token": "The bot token is saved."}[q.Get("done")]}
	s.showHosts(w, r, u, 200, data)
}

func (s *S) showHosts(w http.ResponseWriter, r *http.Request, u *core.User, status int, data map[string]any) {
	ctx := r.Context()
	all, err := s.CodeHosts.List(ctx)
	if err != nil {
		data["ListError"] = "The code hosts cannot be listed: the database did not answer."
	}
	ms, merr := s.CodeHosts.Modules(ctx) // once: the cards' kinds and the register form
	var hosts []hostVM
	for _, h := range all {
		hv := hostOf(h, ms)
		if !u.CanDecide() { // the token's name is the owner's, as on the Credentials page
			hv.TokenWords = map[bool]string{true: "set", false: "not set"}[hv.HasToken]
		}
		hosts = append(hosts, hv)
	}
	data["Hosts"] = hosts
	if _, ok := data["Bar"]; !ok {
		data["Bar"], data["Done"] = s.hostBar(r, hosts, data["Done"])
	}
	var mods []moduleOpt
	if merr != nil {
		data["ModulesError"] = "The installed code host modules cannot be listed: " + merr.Error()
	} else {
		for _, m := range ms {
			if m.Err != "" {
				continue
			}
			mods = append(mods, hostModuleOf(m))
		}
	}
	data["Modules"] = mods
	if _, ok := data["F"]; !ok {
		f := map[string]string{}
		if len(mods) > 0 {
			f["Module"] = mods[0].Name
		}
		data["F"] = f
	}
	s.show(w, r, u, status, "Code hosts", "code_hosts", data)
}

// hostBar is the Check's result as the outcome of the action that ran it (a host registered, its token saved, Check now): the host named by ?host=, its card's check, green with the
// lead of what was done; a red one is the card's own row (it says what to do there, with the fix links). Nothing named: the page's done bar stays.
func (s *S) hostBar(r *http.Request, hosts []hostVM, done any) (any, any) {
	q := r.URL.Query()
	lead := map[string]string{"registered": "Code host registered. ", "token": "The bot token is saved. ", "checked": ""}
	l, ok := lead[q.Get("done")]
	if q.Get("checked") != "" {
		l, ok = "", true
	}
	if !ok {
		return nil, done
	}
	for _, h := range hosts {
		if h.Name == q.Get("host") && h.Check.Checked {
			if !h.Check.OK { // a failed press is said in the card's own Last check row, with its fix links and Details: the row never points to a banner (journey 2.10)
				return nil, ""
			}
			bar := h.Check
			bar.ID = "host-check-bar"
			bar.Text = l + bar.Text
			return bar, ""
		}
	}
	return nil, done
}

func (s *S) hostRegister(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "register a code host") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	f := r.PostForm
	in := svc.Registration{Module: f.Get("module"), Name: strings.TrimSpace(f.Get("name")), URL: strings.TrimSpace(f.Get("url")), Token: strings.TrimSpace(value(r, "token"))}
	got, err := s.CodeHosts.Register(r.Context(), u.ID, in)
	if err != nil && got.Host.ID == 0 {
		code := svc.Code(err)
		msg := err.Error()
		if code == 500 {
			msg = "The database did not answer; nothing was registered."
		}
		s.showHosts(w, r, u, code, map[string]any{"Refusal": msg, "F": map[string]string{"Module": in.Module, "Name": in.Name, "URL": in.URL}})
		return
	}
	if err != nil { // registered, but the token was not saved or the check did not run: the card says what is missing
		s.showHosts(w, r, u, 200, map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, hostsPath+"?done=registered&host="+url.QueryEscape(got.Host.Name)+"#host-"+url.PathEscape(got.Host.Name), http.StatusSeeOther)
}

func (s *S) hostCheck(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "check a code host") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := r.PostForm.Get("name")
	if _, err := s.CodeHosts.Check(r.Context(), name); err != nil {
		s.showHosts(w, r, u, svc.Code(err), map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, hostsPath+"?checked=1&host="+url.QueryEscape(name)+"#host-"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *S) hostToken(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "set a code host's token") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	name := r.PostForm.Get("name")
	if _, err := s.CodeHosts.SetToken(r.Context(), u.ID, name, strings.TrimSpace(value(r, "token"))); err != nil {
		s.showHosts(w, r, u, svc.Code(err), map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, hostsPath+"?done=token&host="+url.QueryEscape(name)+"#host-"+url.PathEscape(name), http.StatusSeeOther)
}

func (s *S) hostRemove(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "remove a code host") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.CodeHosts.Remove(r.Context(), u.ID, r.PostForm.Get("name")); err != nil {
		s.showHosts(w, r, u, svc.Code(err), map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, hostsPath+"?done=removed", http.StatusSeeOther)
}

// hostPage is one host: its card and the repositories its bot may push to (repo_list).
func (s *S) hostPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	h, err := s.CodeHosts.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The database did not answer.", http.StatusServiceUnavailable)
		return
	}
	mods, _ := s.CodeHosts.Modules(r.Context()) // none listed: the kind kept from the registration
	hs := []hostVM{hostOf(h, mods)}
	data := map[string]any{}
	if b, _ := s.hostBar(r, hs, nil); b != nil {
		data["Bar"] = b
	}
	data["H"] = hs[0]
	if a, err := s.CodeHosts.Repos(r.Context(), h.Name); err != nil {
		data["ReposError"] = err.Error()
	} else {
		data["Repos"] = a.Repos
	}
	s.Core.Render(w, r, u, 200, core.Page{Title: h.Name, Crumbs: []core.Crumb{{Label: "Resources"}, {Label: "Code hosts", Href: hostsPath}, {Label: h.Name}},
		Body: s.body("code_host", withCanEdit(data, u))})
}

// ---- the project's pick of a host and a repository

func (s *S) pickPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showPick(w, r, u, 200, r.URL.Query().Get("host"), map[string]any{})
}

func (s *S) showPick(w http.ResponseWriter, r *http.Request, u *core.User, status int, host string, data map[string]any) {
	ctx, slug := r.Context(), r.PathValue("slug")
	pc, err := s.CodeHosts.Project(ctx, slug)
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The database did not answer.", http.StatusServiceUnavailable)
		return
	}
	hs, _ := s.CodeHosts.List(ctx)
	mods, _ := s.CodeHosts.Modules(ctx)
	var hosts []hostVM
	for _, h := range hs {
		hosts = append(hosts, hostOf(h, mods))
	}
	if host == "" {
		switch {
		case pc.Host != nil:
			host = pc.Host.Name
		case pc.Match != nil:
			host = pc.Match.Name
		case len(hs) == 1:
			host = hs[0].Name
		}
	}
	data["Slug"], data["Hosts"], data["Host"] = slug, hosts, host
	for _, h := range hosts {
		if h.Name == host && h.CanCreate && h.HasToken {
			data["CanCreate"] = true
		}
	}
	if _, ok := data["NewName"]; !ok {
		data["NewName"] = slug // the repository's name is the project's slug unless the owner types another
	}
	cur, base := pc.Repo, ""
	if cur == "" {
		cur = pc.HandRepo
	}
	base, _ = pc.Config["base"].(string)
	if _, ok := data["Repo"]; !ok {
		data["Repo"] = cur
	}
	if _, ok := data["Base"]; !ok {
		data["Base"] = base
	}
	if host != "" {
		if a, err := s.CodeHosts.Repos(ctx, host); err != nil {
			data["ReposError"] = err.Error()
		} else {
			data["Repos"] = a.Repos
		}
	}
	s.Core.Render(w, r, u, status, core.Page{Title: slug + " code host", Crumbs: []core.Crumb{{Label: slug, Href: "/projects/" + slug + "/settings"}, {Label: "Code host"}},
		Body: s.body("code_host_pick", withCanEdit(data, u))})
}

// pickDone is the page after a pick: back to the Settings page, with the health and the webhook in words.
func (s *S) pickDone(w http.ResponseWriter, r *http.Request, u *core.User, slug string, p svc.Picked) {
	data := map[string]any{"Slug": slug, "P": p}
	s.Core.Render(w, r, u, 200, core.Page{Title: slug + " code host", Crumbs: []core.Crumb{{Label: slug, Href: "/projects/" + slug + "/settings"}, {Label: "Code host"}},
		Body: s.body("code_host_picked", withCanEdit(data, u))})
}

func (s *S) pickSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "pick a project's code host") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	slug, f := r.PathValue("slug"), r.PostForm
	repo := strings.TrimSpace(f.Get("repo"))
	if typed := strings.TrimSpace(f.Get("repo_typed")); typed != "" {
		repo = typed
	}
	p, err := s.CodeHosts.PickForProject(r.Context(), u.ID, slug, f.Get("host"), repo, f.Get("base"))
	if err != nil {
		s.showPick(w, r, u, svc.Code(err), f.Get("host"), map[string]any{"Refusal": err.Error(), "Repo": repo, "Base": f.Get("base")})
		return
	}
	s.pickDone(w, r, u, slug, p)
}

// repoCreate is "Create a repository": the bot makes it on the host, named as the owner left the prefilled name, and it is picked for the project.
func (s *S) repoCreate(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "create a project's repository") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	slug, f := r.PathValue("slug"), r.PostForm
	name := strings.TrimSpace(f.Get("name"))
	p, err := s.CodeHosts.CreateRepoForProject(r.Context(), u.ID, slug, f.Get("host"), name)
	if err != nil {
		s.showPick(w, r, u, svc.Code(err), f.Get("host"), map[string]any{"Refusal": err.Error(), "NewName": name})
		return
	}
	s.pickDone(w, r, u, slug, p)
}

func (s *S) useHost(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "move a project to a code host") {
		return
	}
	slug := r.PathValue("slug")
	p, err := s.CodeHosts.UseHostInstead(r.Context(), u.ID, slug)
	if err != nil {
		s.showPick(w, r, u, svc.Code(err), "", map[string]any{"Refusal": err.Error()})
		return
	}
	s.pickDone(w, r, u, slug, p)
}

func (s *S) byHand(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "configure a project's connector by hand") {
		return
	}
	slug := r.PathValue("slug")
	if err := s.CodeHosts.ConfigureByHand(r.Context(), u.ID, slug); err != nil {
		s.showPick(w, r, u, svc.Code(err), "", map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, "/projects/"+url.PathEscape(slug)+"/settings#connector-section", http.StatusSeeOther)
}
