package projects

// The project's Targets tab (design v3 "Targets"): what the project's agents work on, one Bootstrap card each. A target is reached by one MCP server, which "Add target" makes in the
// same form (address, sign-in, then a check), so the owner does not go to Tool servers first. The service holds every rule (pkg/service/integrations Targets); this page parses, calls
// one service method and shows the answer. Remove is the one dialog of Integrations (/integrations/remove, kind target).

import (
	"net/http"
	"net/url"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

// targetVM is one card.
type targetVM struct {
	Name, Address, ServerName, ServerHref string
	OwnServer, Stdio                      bool // the server is this project's own (its address and sign-in are edited here); it is started inside the run
	MayChange                             bool
	Tools, Read, Write                    int
	Checked, CheckOK                      bool
	CheckAt, CheckText                    string
	SignIn, Credential                    string
	Form                                  targetForm // the edit form, filled from the stored target
	Part                                  formPart
	RemoveHref                            string
}

type credGroup struct {
	Label string
	Opts  []opt
}

// formPart is what the shared parts of the add and edit forms (templates tsignin and tmay) draw: the form's values, the prefix of its ids and the pickers.
type formPart struct {
	F      targetForm
	P      string
	Groups []credGroup
	Stdio  bool // the target's server is started inside the run: no "only read it"
}

// targetForm is the add and edit form, from the stored target or from what was posted.
type targetForm struct {
	Name, URL, SignIn, Cred, User string
	MayChange                     bool
}

type opt struct {
	Value, Label string
	On           bool
}

func targetOf(t domain.Target, owner bool) targetVM {
	ts := t.Server
	v := targetVM{Name: t.Name, Address: ts.Address(), ServerName: ts.Name, ServerHref: svc.ToolServerHref(ts.Name), MayChange: t.MayChange, OwnServer: ts.Scope.Project == t.Project, Stdio: ts.Transport == domain.TransportStdio,
		SignIn: ts.SignInWords(), RemoveHref: "/integrations/remove?kind=target&name=" + url.QueryEscape(domain.TargetKey(t.Project, t.Name))}
	v.Read, v.Write = ts.ToolCounts()
	v.Tools = v.Read + v.Write
	if !ts.LastCheck.At.IsZero() {
		o := ts.LastCheck.Owner(domain.KindToolServer, ts.Name)
		v.Checked, v.CheckOK, v.CheckAt, v.CheckText = true, o.OK, ts.LastCheck.At.UTC().Format("2006-01-02 15:04")+" UTC", o.Text
	}
	if !owner { // credential names are the owner's, as on the Credentials page
		v.SignIn = map[string]string{domain.SignInToken: "a credential", domain.SignInBasic: "a user name and a password (credentials)"}[ts.Auth.Kind]
		if v.SignIn == "" {
			v.SignIn = ts.SignInWords()
		}
	}
	v.Credential = ts.SignInWords()
	v.Form = targetForm{Name: t.Name, URL: ts.URL, SignIn: ts.Auth.Kind, Cred: ts.Auth.Cred, User: ts.Auth.User, MayChange: t.MayChange}
	return v
}

// targetSaveOf reads the add and edit form.
func targetSaveOf(f url.Values) (domain.TargetSave, targetForm) {
	v := targetForm{Name: strings.TrimSpace(f.Get("name")), URL: strings.TrimSpace(f.Get("url")), SignIn: f.Get("sign_in"), Cred: f.Get("cred"), User: f.Get("user"), MayChange: f.Get("may_change") == "change"}
	ts := domain.ToolServer{URL: v.URL, Auth: domain.ToolAuth{Kind: domain.SignInNone}}
	switch v.SignIn {
	case domain.SignInToken:
		ts.Auth = domain.ToolAuth{Kind: domain.SignInToken, Cred: v.Cred}
	case domain.SignInBasic:
		ts.Auth = domain.ToolAuth{Kind: domain.SignInBasic, Cred: v.Cred, User: v.User}
	}
	return domain.TargetSave{Name: v.Name, MayChange: v.MayChange, Server: ts}, v
}

func (s *S) targetsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showTargets(w, r, u, http.StatusOK, nil)
}

// showTargets draws the tab. extra carries a refusal and the posted form ("Add", or "Edit" with the name of the target it was for).
func (s *S) showTargets(w http.ResponseWriter, r *http.Request, u *core.User, status int, extra map[string]any) {
	ctx, slug := r.Context(), r.PathValue("slug")
	ts, err := s.Targets.List(ctx, slug)
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The database did not answer.", http.StatusServiceUnavailable)
		return
	}
	var groups []credGroup
	if u.CanDecide() {
		groups = s.credGroups(r, slug)
	}
	posted, _ := extra["Posted"].(targetForm)
	var cards []targetVM
	for _, t := range ts {
		c := targetOf(t, u.CanDecide())
		f := c.Form
		if extra["RefusedFor"] == t.Name { // what the owner typed stays in the form that was refused
			f = posted
		}
		c.Part = formPart{F: f, P: "e-" + t.Name, Groups: groups, Stdio: c.Stdio}
		cards = append(cards, c)
	}
	add := targetForm{SignIn: domain.SignInNone, MayChange: true}
	if extra["RefusedFor"] == "" && extra["Refusal"] != nil {
		add = posted
	}
	data := map[string]any{"Refusal": "", "RefusedFor": "", "Slug": slug, "Cards": cards, "AddPart": formPart{F: add, P: "t", Groups: groups}}
	if s.Env != nil && len(ts) == 0 { // the choice is offered while there is no target; a target answers the slot whatever it says
		if none, err := s.Env.NoTarget(ctx, envsvc.Ref{Project: slug}); err == nil {
			data["NoTarget"], data["NoTargetOffer"] = none, true
		}
	}
	data["Connector"], _ = s.Targets.ProjectConnector(r.Context(), slug)
	data["Done"] = map[string]string{"added": "Target added and its tool server checked.", "saved": "Saved. The next run uses it; a run that is going keeps what it was given.", "checked": "Checked.", "none": "Saved. Steps that use targets now run without one.", "removed": "Target removed."}[r.URL.Query().Get("done")]
	for k, v := range extra {
		data[k] = v
	}
	s.show(w, r, u, status, "Targets", []core.Crumb{{Label: slug, Href: "/projects/" + slug}, {Label: "Targets"}}, "targets", data)
}

// credGroups are the tool credentials the sign-in pickers offer a target of the project: the project's own, then the shared ones.
func (s *S) credGroups(r *http.Request, slug string) []credGroup {
	cs, _ := s.Targets.CredentialChoices(r.Context())
	var own, shared []opt
	for _, c := range cs {
		o := opt{Value: c.Name, Label: c.DisplayName()}
		switch c.Scope.Project {
		case "":
			shared = append(shared, o)
		case slug:
			own = append(own, o)
		}
	}
	var out []credGroup
	if len(own) > 0 {
		out = append(out, credGroup{"This project's own", own})
	}
	if len(shared) > 0 {
		out = append(out, credGroup{"Shared by every project", shared})
	}
	return out
}

func (s *S) targetFail(w http.ResponseWriter, r *http.Request, u *core.User, err error, key string, f targetForm) {
	msg := err.Error()
	if svc.Code(err) == 500 {
		msg = "The database did not answer; nothing was changed."
	}
	s.showTargets(w, r, u, svc.Code(err), map[string]any{"Refusal": msg, "RefusedFor": key, "Posted": f})
}

func (s *S) targetAdd(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner adds a target.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	in, f := targetSaveOf(r.PostForm)
	slug := r.PathValue("slug")
	if _, err := s.Targets.Add(r.Context(), u.ID, slug, in); err != nil {
		s.targetFail(w, r, u, err, "", f)
		return
	}
	if s.Targets.Servers.Checker != nil {
		s.Targets.Check(r.Context(), slug, in.Name) // records the tools it offers; a server that does not answer does not undo the add, and the card says so
	}
	http.Redirect(w, r, svc.TargetsHref(slug)+"?done=added", http.StatusSeeOther)
}

func (s *S) targetSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes a target.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	in, f := targetSaveOf(r.PostForm)
	slug, name := r.PathValue("slug"), r.PathValue("name")
	if err := s.Targets.Save(r.Context(), u.ID, slug, name, in); err != nil {
		s.targetFail(w, r, u, err, name, f)
		return
	}
	if s.Targets.Servers.Checker != nil {
		s.Targets.Check(r.Context(), slug, in.Name)
	}
	http.Redirect(w, r, svc.TargetsHref(slug)+"?done=saved", http.StatusSeeOther)
}

// noTarget sets or clears "This project works on no target" (a new version of the project's environment; the one answer of the slot target it keeps).
func (s *S) noTarget(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes what the project works on.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	slug := r.PathValue("slug")
	if _, err := s.Env.SetNoTarget(r.Context(), u.ID, envsvc.Ref{Project: slug}, r.PostForm.Get("none") == "on"); err != nil {
		s.targetFail(w, r, u, err, "", targetForm{})
		return
	}
	http.Redirect(w, r, svc.TargetsHref(slug)+"?done=none", http.StatusSeeOther)
}

func (s *S) targetCheck(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner checks a target.", http.StatusForbidden)
		return
	}
	slug := r.PathValue("slug")
	if _, err := s.Targets.Check(r.Context(), slug, r.PathValue("name")); err != nil {
		s.targetFail(w, r, u, err, "", targetForm{})
		return
	}
	http.Redirect(w, r, svc.TargetsHref(slug)+"?done=checked", http.StatusSeeOther)
}
