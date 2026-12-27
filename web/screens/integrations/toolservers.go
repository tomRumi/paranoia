package integrations

// Resources → Tool servers (design v3 M3 §7.4): the one place a tool server (an MCP server) is added, edited, checked and removed, HTTP servers and servers started inside
// the run (stdio) alike. A project's Settings and its Environment link here; they only pick.

import (
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

const toolsPath = "/integrations/tools"

// serverVM is one row of the list.
type serverVM struct {
	Name, Kind, Address, Scope, SignIn, Href string
	Check                                    checkVM
	TargetOf                                 []string // the projects whose target it is reached by: the list says "Target of <project>"
	Uses                                     []useVM
	Given                                    string // "every run", "the deputy-owner's own"
}

type seenVM struct{ Name, Class string }

type credOpt struct {
	Value, Label string
	On           bool
}

type credGroup struct {
	Label string
	Opts  []credOpt
}

// formVM is the add/edit form, from the stored server or from what was posted.
type formVM struct {
	New                                     bool
	Name, Transport, URL, Command, Scope    string
	SignIn, Cred, User, Tools, Note         string
	AuthURL, Scopes, BrokerCred             string // sign-in OAuth refresh token: where Connect sends the browser, and what it asks for; BrokerCred: the Broker login of OAuth or SSH
	AllRuns, Keeps, Template, Owned, Seeded bool
	TemplateWords                           string
	Seen                                    []seenVM
	Uses                                    []useVM
	Check                                   checkVM
	Listed, AskAny                          bool // the SSH server: only the commands of Commands, one per line; AskAny: the yes for going back to any command is asked
	Commands                                string
}

func toolUseVM(u domain.Use) useVM {
	switch u.Kind {
	case domain.UseEnvironment:
		if u.Project != "" {
			return useVM{"the environment of " + u.Project, u.Href}
		}
		return useVM{"the " + u.Name + " environment", u.Href}
	case domain.UseSlot:
		return useVM{"slot " + u.Name + " of " + u.Project, u.Href}
	case domain.UseTarget:
		return useVM{"target " + u.Name + " of " + u.Project, u.Href}
	case domain.UseLiveRun:
		return useVM{"run " + u.Name + " (going)", u.Href}
	}
	return useWordsVM(u)
}

func rowOf(s domain.ToolServer, owner bool) serverVM {
	v := serverVM{Name: s.Name, Kind: s.KindWords(), Address: s.Address(), Scope: s.ScopeWords(), SignIn: s.SignInWords(), Href: svc.ToolServerHref(s.Name)}
	if !owner && (s.Auth.Kind == domain.SignInToken || s.Auth.Kind == domain.SignInBasic || s.Auth.Kind == domain.SignInOAuthRefresh || s.Auth.Kind == domain.SignInSSHKey) { // credential names are the owner's (as on the Credentials page)
		v.SignIn = map[string]string{domain.SignInToken: "token (a credential)", domain.SignInBasic: "user and password (credentials)", domain.SignInOAuthRefresh: "OAuth refresh token (a credential)", domain.SignInSSHKey: "SSH key (a credential)"}[s.Auth.Kind]
	}
	v.Check = checkOf(domain.KindToolServer, s.Name, s.LastCheck)
	for _, u := range s.UsedBy {
		v.Uses = append(v.Uses, toolUseVM(u))
		if u.Kind == domain.UseTarget {
			v.TargetOf = append(v.TargetOf, u.Project)
		}
	}
	switch {
	case s.OwnerAgent != "":
		v.Given = "the " + s.OwnerAgent + "'s own (never through an environment)"
	case s.AllRuns:
		v.Given = "every run"
	}
	return v
}

// kindSSH is the form's third kind: the broker's own SSH server. It is stored as an HTTP-kind row at domain.BuiltinSSH, so the form says its address and sign-in itself.
const kindSSH = "ssh"

func formOfServer(s domain.ToolServer) formVM {
	f := formVM{Name: s.Name, Transport: s.Transport, URL: s.URL, Command: strings.Join(s.Command, "\n"), Scope: s.Scope.Project, SignIn: s.Auth.Kind, Cred: s.Auth.Cred, User: s.Auth.User, AuthURL: s.Auth.AuthURL, Scopes: s.Auth.Scopes,
		Tools: strings.Join(s.Tools, "\n"), Note: s.Note, AllRuns: s.AllRuns, Keeps: s.Keeps, Owned: s.OwnerAgent != "", Seeded: s.Seeded}
	if s.Auth.Kind == domain.SignInTemplate {
		f.Template, f.TemplateWords = true, s.Auth.Path+" · "+s.Auth.Field
	}
	if s.Builtin() {
		f.Transport, f.URL = kindSSH, ""
		f.Listed, f.Commands = len(s.Commands) > 0, strings.Join(s.Commands, "\n")
	}
	if s.Auth.BrokerSignIn() {
		f.BrokerCred, f.Cred = s.Auth.Cred, ""
	}
	for t, c := range s.Classes {
		f.Seen = append(f.Seen, seenVM{t, c})
	}
	sort.Slice(f.Seen, func(i, j int) bool { return f.Seen[i].Name < f.Seen[j].Name })
	for _, u := range s.UsedBy {
		f.Uses = append(f.Uses, toolUseVM(u))
	}
	f.Check = checkOf(domain.KindToolServer, s.Name, s.LastCheck)
	return f
}

// credLabel is a credential's name on a picker (never its vault path): the credential's name, and the field when it holds a field other than value.
func credLabel(c domain.Credential) string {
	if f := c.Vault.Field; f != "" && f != "value" {
		return c.DisplayName() + " (" + f + ")"
	}
	return c.DisplayName()
}

// lines splits a textarea into its non-empty lines (a browser sends CRLF).
func lines(v string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(v, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// serverOfForm reads the add/edit form. The tools are one per line (or comma separated); the command one argument per line; class.<tool> is the select of a seen tool.
func serverOfForm(f url.Values) (domain.ToolServer, formVM) {
	v := formVM{New: f.Get("new") == "1", Name: strings.TrimSpace(f.Get("name")), Transport: f.Get("transport"), URL: strings.TrimSpace(f.Get("url")), Command: f.Get("command"),
		Scope: f.Get("scope"), SignIn: f.Get("sign_in"), Cred: f.Get("cred"), User: f.Get("user"), BrokerCred: f.Get("broker_cred"), AuthURL: strings.TrimSpace(f.Get("auth_url")), Scopes: strings.TrimSpace(f.Get("scopes")), Tools: f.Get("tools"), Note: strings.TrimSpace(f.Get("note")),
		AllRuns: f.Get("all_runs") == "on", Keeps: f.Get("keeps") == "on", Listed: f.Get("commands_mode") == commandsOnly, Commands: f.Get("commands")}
	s := domain.ToolServer{Name: v.Name, Transport: v.Transport, Scope: domain.Scope{Project: v.Scope}, Note: v.Note, AllRuns: v.AllRuns, Keeps: v.Keeps}
	for _, t := range strings.FieldsFunc(v.Tools, func(r rune) bool { return r == '\n' || r == ',' || r == '\r' }) {
		if t = strings.TrimSpace(t); t != "" {
			s.Tools = append(s.Tools, t)
		}
	}
	for k, x := range f {
		if t, ok := strings.CutPrefix(k, "class."); ok && len(x) == 1 && x[0] != "" {
			if s.Classes == nil {
				s.Classes = map[string]string{}
			}
			s.Classes[t] = x[0]
			v.Seen = append(v.Seen, seenVM{t, x[0]})
		}
	}
	sort.Slice(v.Seen, func(i, j int) bool { return v.Seen[i].Name < v.Seen[j].Name })
	if s.Transport == domain.TransportStdio {
		s.Command = lines(v.Command)
		s.Auth = domain.ToolAuth{Kind: domain.SignInNone}
		return s, v
	}
	if s.Transport == kindSSH { // the broker's own server: its address and sign-in are the kind's, the credential is the key
		s.Transport, s.URL, s.Auth = domain.TransportHTTP, domain.BuiltinSSH, domain.ToolAuth{Kind: domain.SignInSSHKey, Cred: v.BrokerCred}
		return s, v
	}
	s.URL = v.URL
	switch v.SignIn {
	case domain.SignInOAuthRefresh:
		s.Auth = domain.ToolAuth{Kind: domain.SignInOAuthRefresh, Cred: v.BrokerCred, AuthURL: v.AuthURL, Scopes: v.Scopes}
	case domain.SignInToken:
		s.Auth = domain.ToolAuth{Kind: domain.SignInToken, Cred: v.Cred}
	case domain.SignInBasic:
		s.Auth = domain.ToolAuth{Kind: domain.SignInBasic, Cred: v.Cred, User: v.User}
	case domain.SignInTemplate:
		s.Auth = domain.ToolAuth{Kind: domain.SignInTemplate} // kept as the server holds it (the service)
		v.Template = true
	default:
		s.Auth = domain.ToolAuth{Kind: domain.SignInNone}
	}
	return s, v
}

func (s *S) toolsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	data := map[string]any{"Done": map[string]string{"removed": "Tool server removed, with the classes of its tools."}[r.URL.Query().Get("done")]}
	all, err := s.ToolServers.List(r.Context())
	if err != nil {
		data["ListError"] = "The tool servers cannot be listed: the database did not answer."
	}
	var rows []serverVM
	for _, x := range all {
		rows = append(rows, rowOf(x, u.CanDecide()))
	}
	data["Servers"] = rows
	s.show(w, r, u, 200, "Tool servers", "tool_servers", data)
}

func (s *S) toolNewPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner adds tool servers.", http.StatusForbidden)
		return
	}
	s.showTool(w, r, u, 200, formVM{New: true, Transport: domain.TransportHTTP, SignIn: domain.SignInNone}, map[string]any{})
}

func (s *S) toolPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	ts, err := s.ToolServers.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The database did not answer.", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	done := map[string]string{"saved": "Saved. The next run uses it; a run that is going keeps what it was given.", "added": "Tool server added. Pick it on an environment, or fill a project's slot with it.", "connected": "Connected: the refresh token is in the vault. Check the server to see its tools."}[q.Get("done")]
	f := formOfServer(ts)
	data := map[string]any{"Done": done}
	if f.Check.Checked && (q.Get("checked") == "1" || (done != "" && !f.Check.OK)) { // the Check's result is the outcome (green with the lead of what was done, or red), not a green bar over a failed Check
		bar := f.Check
		bar.ID = "tool-check"
		if bar.OK {
			bar.Text = map[bool]string{true: done + " ", false: ""}[done != ""] + bar.Text
		}
		data["Bar"], data["Done"] = bar, ""
	}
	s.showTool(w, r, u, 200, f, data)
}

// showTool draws the form with its pickers: the projects for the scope, and the tool credentials for the sign-in, grouped by scope.
func (s *S) showTool(w http.ResponseWriter, r *http.Request, u *core.User, status int, f formVM, data map[string]any) {
	ctx := r.Context()
	scopes, _ := s.ToolServers.Scopes(ctx)
	var projects []string
	for _, sc := range scopes {
		projects = append(projects, sc.Project)
	}
	var groups, broker []credGroup
	if u.CanDecide() {
		cs, _ := s.ToolServers.CredentialChoices(ctx)
		groups = credGroupsOf(cs, domain.ClassTool)
		broker = credGroupsOf(cs, domain.ClassBroker)
	}
	groups = withHeld(groups, f.Cred, f.User)
	broker = withHeld(broker, f.BrokerCred)
	title, back := "New tool server", toolsPath+"/new"
	if !f.New {
		title, back = f.Name, svc.ToolServerHref(f.Name)
	}
	data["F"], data["Projects"], data["CredGroups"], data["BrokerGroups"], data["Classes"] = f, projects, groups, broker, domain.ToolClasses
	data["NewCredential"] = "/integrations/credentials?next=" + url.QueryEscape(back)
	if f.Scope != "" {
		data["NewCredential"] = "/integrations/credentials?project=" + url.QueryEscape(f.Scope) + "&next=" + url.QueryEscape(back)
	}
	data["Kinds"] = []credOpt{{domain.TransportHTTP, "HTTP: reached by Paranoia's broker", f.Transport != domain.TransportStdio && f.Transport != kindSSH}, {domain.TransportStdio, "Started inside the run (stdio)", f.Transport == domain.TransportStdio},
		{kindSSH, "SSH: the broker runs commands on hosts with a key it holds", f.Transport == kindSSH}}
	data["SSH"] = f.Transport == kindSSH
	data["RedirectURI"] = callbackURL(r)
	s.Core.Render(w, r, u, status, core.Page{Title: title, Crumbs: []core.Crumb{{Label: "Resources"}, {Label: "Tool servers", Href: toolsPath}, {Label: title}},
		Body: s.body("tool_server", withCanEdit(data, u))})
}

func withCanEdit(data map[string]any, u *core.User) map[string]any {
	data["CanEdit"] = u.CanDecide()
	return data
}

func (s *S) toolSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "change a tool server") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	ts, f := serverOfForm(r.PostForm)
	if err := s.saveServer(r.Context(), u.ID, ts, &f, r.PostForm); err != nil {
		code := svc.Code(err)
		msg := err.Error()
		if code == 500 {
			msg = "The database did not answer; nothing was changed."
		}
		if !f.New { // the stored server's facts (uses, check, seen tools it was not sent) stay on the page
			if have, gerr := s.ToolServers.Get(r.Context(), f.Name); gerr == nil {
				stored := formOfServer(have)
				f.Uses, f.Check, f.Owned, f.Seeded = stored.Uses, stored.Check, stored.Owned, stored.Seeded
				if f.Template {
					f.TemplateWords = stored.TemplateWords
				}
				if len(f.Seen) == 0 {
					f.Seen = stored.Seen
				}
			}
		}
		s.showTool(w, r, u, code, f, map[string]any{"Refusal": msg})
		return
	}
	// a template sign-in (memory: a token per project and agent) has no credential for a check of no project, so it is not checked here: its tools are seen at a run
	if ts.Transport == domain.TransportHTTP && !f.Template && s.ToolServers.Checker != nil {
		s.ToolServers.Check(r.Context(), ts.Name) // records the tools it offers, which the form then shows for classing; a server that does not answer does not undo the save
	}
	done := "saved"
	if f.New {
		done = "added"
	}
	http.Redirect(w, r, svc.ToolServerHref(ts.Name)+"?done="+done, http.StatusSeeOther)
}

func (s *S) toolCheck(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "check a tool server") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if _, err := s.ToolServers.Check(r.Context(), name); err != nil {
		ts, gerr := s.ToolServers.Get(r.Context(), name)
		if gerr != nil {
			http.NotFound(w, r)
			return
		}
		s.showTool(w, r, u, svc.Code(err), formOfServer(ts), map[string]any{"Refusal": err.Error()})
		return
	}
	// post/redirect/get: the outcome is the stored last check, so a reload of the page does not post the check again
	http.Redirect(w, r, svc.ToolServerHref(name)+"?checked=1", http.StatusSeeOther)
}

func (s *S) toolRemove(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "remove a tool server") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if err := s.ToolServers.Remove(r.Context(), u.ID, name); err != nil {
		ts, gerr := s.ToolServers.Get(r.Context(), name)
		if gerr != nil {
			http.NotFound(w, r)
			return
		}
		data := map[string]any{"Refusal": err.Error()}
		var cr *domain.CannotRemove
		if errors.As(err, &cr) {
			var uses []useVM
			for _, x := range cannotUses(cr) {
				uses = append(uses, holderWords(x))
			}
			data["InUse"] = uses
		}
		s.showTool(w, r, u, svc.Code(err), formOfServer(ts), data)
		return
	}
	http.Redirect(w, r, toolsPath+"?done=removed", http.StatusSeeOther)
}

// credGroupsOf groups the credentials of one class by scope, for a picker.
func credGroupsOf(cs []domain.Credential, class domain.CredentialClass) []credGroup {
	by := map[string][]credOpt{}
	for _, c := range cs {
		if c.Class == class {
			by[c.Scope.Project] = append(by[c.Scope.Project], credOpt{Value: c.Name, Label: credLabel(c)})
		}
	}
	keys := []string{""}
	for k := range by {
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys[1:])
	var groups []credGroup
	for _, k := range keys {
		label := "Shared by every project"
		if k != "" {
			label = "Only project " + k + " (for a server of only " + k + ")"
		}
		if len(by[k]) > 0 {
			groups = append(groups, credGroup{label, by[k]})
		}
	}
	return groups
}

// withHeld puts a credential the server holds that the picker does not offer (deputy_tools' managed token) in front, shown as it is.
func withHeld(groups []credGroup, names ...string) []credGroup {
	for _, n := range names {
		found := n == ""
		for _, g := range groups {
			for _, o := range g.Opts {
				found = found || o.Value == n
			}
		}
		if !found {
			groups = append([]credGroup{{"What it holds now (not offered anew)", []credOpt{{Value: n, Label: domain.CredentialWords(n)}}}}, groups...)
		}
	}
	return groups
}
