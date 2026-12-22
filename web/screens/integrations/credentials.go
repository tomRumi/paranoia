package integrations

// Resources → Credentials (design v3 M3 §3.4): every credential Paranoia holds, by scope and class, with the vault's version and who uses it. Values are write-only: a value
// is read from the POST body only and goes to the service, which hands it to the broker; it is never put in the page, a redirect, the history or a log.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

const credentialsPath = "/integrations/credentials"

type fieldVM struct{ Ref, Field string }

type useVM struct{ Words, Href string }

type entryVM struct {
	Name, Path, Scope, ScopeHref string
	Class, ClassTitle, Words     string
	ReachesAgent, ConnectorOnly  bool
	Managed                      bool
	Holds                        bool
	Version                      int
	Updated, Used                string
	Fields                       []fieldVM
	Uses                         []useVM
	First                        string       // the name of its first row: what Remove and Duplicate send
	DupClass, DupTitle           string       // Duplicate as… makes a credential of the other class
	Check                        *credCheckVM // what its Check showed (?checked=NAME)
}

type classVM struct{ Key, Title, Words string }

func useWordsVM(u domain.Use) useVM {
	switch u.Kind {
	case domain.UseProvider:
		return useVM{"model provider " + u.Name, u.Href}
	case domain.UseToolServer:
		return useVM{"tool server " + u.Name, u.Href}
	case domain.UseConnector:
		return useVM{"connector of " + u.Name, u.Href}
	case domain.UseEnvFile:
		return useVM{"environment " + u.Name + " (a secret file)", u.Href}
	case domain.UseCodeHost:
		return useVM{"code host " + u.Name, u.Href}
	case domain.UseSkillSource:
		return useVM{"skill source " + u.Name, u.Href}
	}
	return useVM{string(u.Kind) + " " + u.Name, u.Href}
}

func entryOf(e svc.Entry) entryVM {
	v := entryVM{Name: e.Name, Path: e.Path, Class: string(e.Class), ClassTitle: e.Class.Title(), Words: e.Class.Words(), ConnectorOnly: e.ConnectorOnly,
		Managed: e.Class == domain.ClassManaged, Holds: e.Value.Version > 0, Version: e.Value.Version, Scope: "All projects"}
	v.ReachesAgent = domain.Credential{Class: e.Class}.ReachesAgent()
	if !e.Scope.Global() || e.Scope.Project != "" {
		v.Scope, v.ScopeHref = "Only "+e.Scope.Project, "/projects/"+e.Scope.Project
	}
	if !e.Value.UpdatedAt.IsZero() && v.Holds {
		v.Updated = e.Value.UpdatedAt.UTC().Format("2006-01-02 15:04")
	}
	if !e.Value.LastUsedAt.IsZero() {
		v.Used = e.Value.LastUsedAt.UTC().Format("2006-01-02 15:04") + " by " + e.Value.LastUsedBy
	}
	for _, r := range e.Rows {
		v.Fields = append(v.Fields, fieldVM{Ref: r.Name, Field: r.Vault.Field})
	}
	if len(e.Rows) > 0 {
		v.First = e.Rows[0].Name
	}
	for _, u := range e.UsedBy {
		v.Uses = append(v.Uses, useWordsVM(u))
	}
	switch e.Class {
	case domain.ClassTool:
		v.DupClass, v.DupTitle = string(domain.ClassFile), domain.ClassFile.Title()
	case domain.ClassFile:
		v.DupClass, v.DupTitle = string(domain.ClassTool), domain.ClassTool.Title()
	}
	return v
}

// filterOf reads the page's filter: scope (all, global or a project's slug; ?project=SLUG is the project tab's link), class, and whether managed ones are shown.
func filterOf(q url.Values) (domain.CredentialFilter, string, string) {
	scope := q.Get("scope")
	if p := q.Get("project"); p != "" {
		scope = p
	}
	var f domain.CredentialFilter
	switch scope {
	case "", "all":
		scope = "all"
	case "global":
		f.Scope = &domain.Scope{}
	default:
		f.Scope = &domain.Scope{Project: scope, ProjectID: -1} // a project's filter is by slug; the id only marks it as not global
	}
	class := q.Get("class")
	for _, c := range domain.CredentialClasses {
		if string(c) == class && c != domain.ClassManaged {
			f.Classes = []domain.CredentialClass{c}
		}
	}
	if len(f.Classes) == 0 {
		class = ""
	}
	f.IncludeManaged = q.Get("managed") == "1"
	return f, scope, class
}

// safeNext is a return path the page may redirect to after an add ("New credential…" of a picker): a path of this site only.
func safeNext(n string) string {
	if strings.HasPrefix(n, "/") && !strings.HasPrefix(n, "//") && !strings.ContainsAny(n, "\\\r\n") {
		return n
	}
	return ""
}

var done = map[string]string{
	"added":      "Credential added. Its value is not shown; the version on its line counts it.",
	"set":        "Value saved. It is not shown; the version on its line counts it. The old value is kept as the previous version in the vault.",
	"removed":    "Credential removed: its rows and its vault entry, with every version, are gone.",
	"duplicated": "Second credential made, with its own name and value. Point the other use at it, then the two are rotated together on purpose.",
}

func (s *S) credentialsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner sees the credentials.", http.StatusForbidden)
		return
	}
	msg := done[r.URL.Query().Get("done")]
	if n := r.URL.Query().Get("removed"); n != "" && r.URL.Query().Get("done") == "removed" {
		msg = "Removed " + n + "."
	}
	s.showCredentials(w, r, u, 200, map[string]any{"Done": msg})
}

func (s *S) showCredentials(w http.ResponseWriter, r *http.Request, u *core.User, status int, data map[string]any) {
	f, scope, class := filterOf(r.URL.Query())
	if r.Method == http.MethodPost { // a refused form keeps the filter it was sent from
		f, scope, class = filterOf(url.Values{"scope": {r.PostForm.Get("in_scope")}, "class": {r.PostForm.Get("in_class")}, "managed": {r.PostForm.Get("in_managed")}})
	}
	l, err := s.Credentials.List(r.Context(), f)
	if err != nil {
		data["ListError"] = "The credentials cannot be listed: the database did not answer."
	}
	var entries []entryVM
	for _, e := range l.Entries {
		v := entryOf(e)
		if c := r.URL.Query().Get("checked"); c != "" && c == e.Name {
			cv := s.credCheckOf(r.Context(), e.UsedBy, notRunOf(r.URL.Query()["notrun"]))
			v.Check = &cv
		}
		entries = append(entries, v)
	}
	var classes []classVM
	for _, c := range []domain.CredentialClass{domain.ClassTool, domain.ClassBroker, domain.ClassProviderKey, domain.ClassFile} {
		classes = append(classes, classVM{string(c), c.Title(), c.Words()})
	}
	var projects []string
	for _, sc := range l.Scopes {
		projects = append(projects, sc.Project)
	}
	data["Entries"], data["Managed"], data["ShowManaged"], data["VaultWords"] = entries, l.Managed, f.IncludeManaged, l.VaultWords
	data["Scope"], data["Class"], data["Classes"], data["Projects"] = scope, class, classes, projects
	data["Available"] = s.Credentials.Vault != nil
	if r.URL.Query().Get("add") == "1" { // the Add a credential button of the page head opens the form
		data["AddOpen"] = true
	}
	if _, ok := data["Next"]; !ok {
		data["Next"] = safeNext(r.URL.Query().Get("next"))
	}
	if _, ok := data["Form"]; !ok {
		data["Form"] = map[string]string{"scope": map[bool]string{true: scope}[scope != "all" && scope != "global"], "class": string(domain.ClassTool), "field_1": "value"}
	}
	data["FieldSlots"] = []int{1, 2, 3, 4, 5, 6, 7, 8}
	s.show(w, r, u, status, "Credentials", "credentials", data)
}

// refuse re-renders the page with the service's refusal: its words, and for a Remove of a used one, each user with its link.
func (s *S) refuse(w http.ResponseWriter, r *http.Request, u *core.User, err error, data map[string]any) {
	var cr *domain.CannotRemove
	if errors.As(err, &cr) {
		var uses []useVM
		for _, x := range cannotUses(cr) {
			uses = append(uses, holderWords(x))
		}
		data["InUse"], data["InUseName"] = uses, cr.Name
	}
	code := svc.Code(err)
	if code == 500 {
		data["Refusal"] = "The database did not answer; nothing was changed."
	} else {
		data["Refusal"] = err.Error()
	}
	s.showCredentials(w, r, u, code, data)
}

func (s *S) owner(w http.ResponseWriter, r *http.Request, u *core.User, what string) bool {
	if !u.CanDecide() || !core.SameOrigin(r) {
		http.Error(w, "Only the owner can "+what+", from this site.", http.StatusForbidden)
		return false
	}
	return true
}

// parse reads the form; the body may carry values up to the service's bound per field.
func parse(w http.ResponseWriter, r *http.Request, fields int) error {
	r.Body = http.MaxBytesReader(w, r.Body, int64(fields)*(svc.ValueMax+4096)+64<<10)
	if err := r.ParseForm(); err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			return fmt.Errorf("The form is too big: a value is at most 1 MiB. Nothing was written.")
		}
		return fmt.Errorf("The form could not be read. Nothing was written.")
	}
	return nil
}

// value is a value box's text as the owner typed it: a browser sends a textarea's newlines as CRLF (a lone CR is left as it is).
func value(r *http.Request, key string) string {
	v := strings.ReplaceAll(r.PostForm.Get(key), "\r\n", "\n")
	r.PostForm.Del(key)
	r.Form.Del(key)
	return v
}

// back is where a change lands: the return path of a picker, else the page with its filter and the done banner.
func back(r *http.Request, what string) string {
	if n := safeNext(r.PostForm.Get("next")); n != "" {
		return n
	}
	q := url.Values{"done": {what}}
	for _, k := range []string{"scope", "class", "managed"} {
		if v := r.PostForm.Get("in_" + k); v != "" && v != "all" {
			q.Set(k, v)
		}
	}
	return credentialsPath + "?" + q.Encode()
}

func (s *S) credentialAdd(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "add a credential") {
		return
	}
	if err := parse(w, r, domain.MaxFields); err != nil {
		s.showCredentials(w, r, u, 413, map[string]any{"Refusal": err.Error()})
		return
	}
	form := map[string]string{"name": strings.TrimSpace(r.PostForm.Get("name")), "scope": r.PostForm.Get("scope"), "class": r.PostForm.Get("class"), "connector_only": r.PostForm.Get("connector_only")}
	n := domain.NewCredential{Name: form["name"], Scope: domain.Scope{Project: form["scope"]}, Class: domain.CredentialClass(form["class"]), ConnectorOnly: form["connector_only"] == "on"}
	values := map[string]string{}
	for i := 1; i <= domain.MaxFields; i++ {
		k := strconv.Itoa(i)
		f := strings.TrimSpace(r.PostForm.Get("field_" + k))
		v := value(r, "value_"+k)
		form["field_"+k] = f
		if f == "" {
			if v != "" {
				s.showCredentials(w, r, u, 422, map[string]any{"Refusal": "A value was typed without its field name; nothing was added.", "Form": form, "Next": safeNext(r.PostForm.Get("next")), "AddOpen": true})
				return
			}
			continue
		}
		n.Fields = append(n.Fields, f)
		if v != "" {
			values[f] = v
		}
	}
	if _, err := s.Credentials.Declare(r.Context(), u.ID, n, values); err != nil {
		if svc.Code(err) != 500 && strings.Contains(err.Error(), "was added") { // declared; a value did not reach the vault: the line shows it, with its box
			s.refuse(w, r, u, err, map[string]any{})
			return
		}
		s.refuse(w, r, u, err, map[string]any{"Form": form, "Next": safeNext(r.PostForm.Get("next")), "AddOpen": true})
		return
	}
	http.Redirect(w, r, back(r, "added"), http.StatusSeeOther)
}

func (s *S) credentialSet(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "set a credential's value") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		s.showCredentials(w, r, u, 413, map[string]any{"Refusal": err.Error()})
		return
	}
	name := r.PostForm.Get("name")
	if err := s.Credentials.Set(r.Context(), u.ID, name, value(r, "value")); err != nil {
		s.refuse(w, r, u, err, map[string]any{"RefusalFor": name})
		return
	}
	http.Redirect(w, r, back(r, "set"), http.StatusSeeOther)
}

func (s *S) credentialRemove(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "remove a credential") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		s.showCredentials(w, r, u, 400, map[string]any{"Refusal": err.Error()})
		return
	}
	if err := s.Credentials.Remove(r.Context(), u.ID, r.PostForm.Get("name")); err != nil {
		s.refuse(w, r, u, err, map[string]any{})
		return
	}
	http.Redirect(w, r, back(r, "removed"), http.StatusSeeOther)
}

func (s *S) credentialDuplicate(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "duplicate a credential") {
		return
	}
	if err := parse(w, r, domain.MaxFields); err != nil {
		s.showCredentials(w, r, u, 413, map[string]any{"Refusal": err.Error()})
		return
	}
	values := map[string]string{}
	for k := range r.PostForm {
		if f, ok := strings.CutPrefix(k, "value."); ok {
			if v := value(r, k); v != "" {
				values[f] = v
			}
		}
	}
	if _, err := s.Credentials.Duplicate(r.Context(), u.ID, r.PostForm.Get("from"), strings.TrimSpace(r.PostForm.Get("name")), domain.CredentialClass(r.PostForm.Get("class")), values); err != nil {
		s.refuse(w, r, u, err, map[string]any{"RefusalFor": r.PostForm.Get("from")})
		return
	}
	http.Redirect(w, r, back(r, "duplicated"), http.StatusSeeOther)
}

// notRunOf is the uses whose check did not run on the press that led here.
func notRunOf(keys []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}
