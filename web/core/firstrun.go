package core

import (
	"errors"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/store"
)

// The first-run page (journey 1): the URL install.sh prints carries a one-time token. GET /first-run?token=... checks it, keeps it in a cookie for this page only and redirects to
// /first-run, so the token is not in the address bar, the history or a Referer after the first visit. The form there creates the owner account, spends the token and signs the owner in.
// Once an owner exists none of it works: the page sends everyone to /login.
const frCookie = "aofr"

func (s *Server) firstRunPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store") // the token is in this request's URL or cookie, and the 303 sets the cookie
	token := r.URL.Query().Get("token")
	fromURL := token != ""
	if !fromURL {
		if c, err := r.Cookie(frCookie); err == nil {
			token = c.Value
		}
	}
	if !s.firstRunOK(w, r, token) {
		return
	}
	if fromURL {
		http.SetCookie(w, &http.Cookie{Name: frCookie, Value: token, Path: "/first-run", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: OverHTTPS(r), MaxAge: int(store.FirstRunTTL.Seconds())})
		http.Redirect(w, r, "/first-run", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "firstrun.html", map[string]any{"Title": "Create the owner account", "Login": "owner", "MinLen": minPassword})
}

// firstRunOK answers an owner that exists (to /login) or a token that does not work (a page with words) and says whether the token works.
func (s *Server) firstRunOK(w http.ResponseWriter, r *http.Request, token string) bool {
	err := store.FirstRun{DB: s.DB}.Check(r.Context(), token)
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrOwnerExists):
		http.SetCookie(w, &http.Cookie{Name: frCookie, Value: "", Path: "/first-run", MaxAge: -1})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	case errors.Is(err, store.ErrTokenInvalid):
		s.render(w, http.StatusGone, "firstrun.html", map[string]any{"Title": "First-run link", "Gone": true, "NoToken": token == ""})
	default:
		http.Error(w, dbDown, http.StatusServiceUnavailable)
	}
	return false
}

func (s *Server) firstRunPost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	c, _ := r.Cookie(frCookie)
	token := ""
	if c != nil {
		token = c.Value
	}
	ip := clientIP(r)
	if ok, wait := s.byIP.take("fr:" + ip); !ok {
		http.Error(w, "Too many attempts. Wait "+wait.Round(1e9).String()+".", http.StatusTooManyRequests)
		return
	}
	if !s.firstRunOK(w, r, token) {
		return
	}
	s.byIP.give("fr:" + ip) // the token works: no failed try
	login, pw := strings.TrimSpace(r.PostForm.Get("login")), r.PostForm.Get("password")
	refuse := func(msg string) {
		s.render(w, http.StatusUnprocessableEntity, "firstrun.html", map[string]any{"Title": "Create the owner account", "Login": login, "Error": msg, "MinLen": minPassword})
	}
	if err := CheckNewPassword(pw); err != nil {
		refuse(err.Error() + ".")
		return
	}
	if pw != r.PostForm.Get("confirm") {
		refuse("The two passwords are not the same.")
		return
	}
	hash, err := HashPassword(pw)
	if err != nil {
		http.Error(w, "internal error", 500)
		return
	}
	id, err := store.FirstRun{DB: s.DB}.CreateOwner(r.Context(), token, login, hash)
	switch {
	case errors.Is(err, store.ErrLoginInvalid), errors.Is(err, store.ErrLoginTaken):
		refuse(err.Error() + ".")
		return
	case errors.Is(err, store.ErrOwnerExists), errors.Is(err, store.ErrTokenInvalid):
		s.firstRunOK(w, r, token)
		return
	case err != nil:
		http.Error(w, "internal error", 500)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: frCookie, Value: "", Path: "/first-run", MaxAge: -1})
	if !s.startSession(w, r, id) {
		return
	}
	s.audit(r, id, "auth.login", "first sign-in from "+ip)
	http.Redirect(w, r, "/board", http.StatusSeeOther)
}
