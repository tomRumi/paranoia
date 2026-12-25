package integrations

// Sign in with Claude (pkg/service/integrations SignIns): start from the add or key form, then a page with the link, the one field for the code, and Cancel. The code is read
// from the POST body only and handed to the service; it is never put back in a page or a redirect. The page asks for changes on an element of its own and loads itself again
// on one, so nothing replaces the field while the owner types.

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

const signInPath = "/integrations/signin"

func (s *S) signInRoutes(m *http.ServeMux, a func(bool, func(http.ResponseWriter, *http.Request, *core.User)) http.HandlerFunc) {
	m.HandleFunc("POST "+signInPath, a(false, s.signInStart))
	m.HandleFunc("GET "+signInPath+"/{id}", a(true, s.signInPage))
	m.HandleFunc("GET "+signInPath+"/{id}/state", a(true, s.signInState))
	m.HandleFunc("POST "+signInPath+"/{id}/code", a(false, s.signInCode))
	m.HandleFunc("POST "+signInPath+"/{id}/cancel", a(false, s.signInCancel))
}

func (s *S) signInStart(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "sign in") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		s.showProviders(w, r, u, 413, map[string]any{"Refusal": err.Error()})
		return
	}
	value(r, "key") // the add form's paste field: a sign-in takes none
	f := r.PostForm
	module, name, change, next := f.Get("module"), strings.TrimSpace(f.Get("name")), f.Get("change") != "", core.LocalPath(f.Get("next"))
	id, err := s.SignIns.Start(r.Context(), u.ID, module, name, change, next)
	if err == nil {
		v, _ := s.SignIns.View(u.ID, id)
		http.Redirect(w, r, signInHref(id, "", againOf(v).query()), http.StatusSeeOther)
		return
	}
	code, msg := svc.Code(err), err.Error()
	if code == 500 {
		msg = "The database did not answer; nothing was started."
	}
	if change {
		s.showProviderAs(w, r, u, code, name, "provider_key", map[string]any{"Refusal": msg})
		return
	}
	data := map[string]any{"Refusal": msg, "Next": next}
	if m, err := s.Providers.Module(r.Context(), module); err == nil {
		data["Form"] = map[string]string{"auth": string(domain.AuthAnthropicOAuth), "name": name}
		s.showNew(w, r, u, code, m.Name, data)
		return
	}
	s.showProviders(w, r, u, code, data)
}

// signInAgain is what starting a sign-in once more needs. The page's address carries it, so the button is still there after the app restarted and forgot the sign-in.
type signInAgain struct {
	Module, Name, Next string
	Change             bool
}

func againOf(v svc.SignInView) signInAgain {
	return signInAgain{Module: v.Module, Name: v.Provider, Next: v.Next, Change: !v.Adding}
}

func againFrom(q url.Values) signInAgain {
	return signInAgain{Module: q.Get("module"), Name: q.Get("name"), Next: core.LocalPath(q.Get("next")), Change: q.Get("change") != ""}
}

func (a signInAgain) query() string {
	q := url.Values{"module": {a.Module}, "name": {a.Name}}
	if a.Change {
		q.Set("change", "1")
	}
	if a.Next != "" {
		q.Set("next", a.Next)
	}
	return q.Encode()
}

// signInHref is an address of one sign-in; do is "", "/code" or "/cancel".
func signInHref(id, do, query string) string {
	return signInPath + "/" + url.PathEscape(id) + do + "?" + query
}

// signInPage is one open or ended sign-in; a saved one goes to the provider (or back to where it was started from).
func (s *S) signInPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner signs in.", http.StatusForbidden)
		return
	}
	v, ok := s.SignIns.View(u.ID, r.PathValue("id"))
	if ok && v.State == svc.SignInDone {
		to := v.Next
		if to == "" {
			to = providersPath + "/" + url.PathEscape(v.Provider) + "?done=signedin"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	s.showSignIn(w, r, u, 200, v, ok, "")
}

func (s *S) showSignIn(w http.ResponseWriter, r *http.Request, u *core.User, status int, v svc.SignInView, ok bool, refusal string) {
	w.Header().Set("Cache-Control", "no-store")
	again := againFrom(r.URL.Query())
	if ok {
		again = againOf(v)
	}
	q := again.query()
	s.show(w, r, u, status, "Sign in with Claude", "provider_signin", map[string]any{"V": v, "Open": ok, "Refusal": refusal, "Again": again,
		"Self": signInHref(v.ID, "", q), "CodeHref": signInHref(v.ID, "/code", q), "CancelHref": signInHref(v.ID, "/cancel", q)})
}

// signInState answers the page's question "has anything changed since version v": no, or load the page again.
func (s *S) signInState(w http.ResponseWriter, r *http.Request, u *core.User) {
	v, ok := s.SignIns.View(u.ID, r.PathValue("id"))
	if !ok || strconv.Itoa(v.Version) != r.URL.Query().Get("v") {
		w.Header().Set("HX-Refresh", "true")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *S) signInCode(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := r.PathValue("id")
	if !s.owner(w, r, u, "sign in") {
		return
	}
	err := parse(w, r, 1)
	status := 413
	if err == nil {
		err = s.SignIns.Code(u.ID, id, strings.TrimSpace(value(r, "code")))
		status = svc.Code(err)
	}
	if err != nil {
		v, ok := s.SignIns.View(u.ID, id)
		s.showSignIn(w, r, u, status, v, ok, err.Error())
		return
	}
	http.Redirect(w, r, signInHref(id, "", r.URL.RawQuery), http.StatusSeeOther)
}

func (s *S) signInCancel(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := r.PathValue("id")
	if !s.owner(w, r, u, "cancel a sign-in") {
		return
	}
	if err := s.SignIns.Cancel(u.ID, id); err != nil {
		s.showSignIn(w, r, u, svc.Code(err), svc.SignInView{}, false, "")
		return
	}
	http.Redirect(w, r, signInHref(id, "", r.URL.RawQuery), http.StatusSeeOther)
}
