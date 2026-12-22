package integrations

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

// Connecting an oauth_refresh tool server (slice 9B): the page's Connect sends the owner's browser to the provider, the provider sends it back to oauthCallbackPath with a code and the state,
// and the broker trades the code and saves the refresh token. The rules of the state are the service's (pkg/service/integrations oauthconnect.go); this file is the browser's side of it.

const (
	oauthCallbackPath = "/integrations/oauth/callback"
	stateCookie       = "ao_oauth_state"
)

// callbackURL is the address the provider sends the browser back to: this app's own address as the browser reached it (the request's host, which the same-origin rule of every write already
// holds to), and https unless the host is this machine and the browser came in plain (core.OverHTTPS: a direct tls request, or the proxy on this machine saying https; a header from any other
// peer is not believed). The page shows it, so the owner registers exactly this at the provider.
func callbackURL(r *http.Request) string {
	scheme := "https"
	if !core.OverHTTPS(r) && isThisMachine(r.Host) {
		scheme = "http"
	}
	return scheme + "://" + r.Host + oauthCallbackPath
}

func isThisMachine(hostport string) bool {
	h := hostport
	if x, _, err := net.SplitHostPort(hostport); err == nil {
		h = x
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return h == "localhost" || (ip != nil && ip.IsLoopback())
}

// toolConnect starts the connection and sends the browser to the provider; the state goes into a cookie of this browser (HttpOnly, for the window the service allows).
func (s *S) toolConnect(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "connect a tool server") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	redirect := callbackURL(r)
	authURL, state, err := s.ToolServers.BeginConnect(r.Context(), u.ID, name, redirect)
	if err != nil {
		s.refuseTool(w, r, u, name, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: oauthCallbackPath, MaxAge: int(svc.ConnectWindow / time.Second), HttpOnly: true, Secure: strings.HasPrefix(redirect, "https:"), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, authURL, http.StatusSeeOther)
}

// oauthCallback is where the provider sends the browser back. The state must be the one this owner started in this browser; neither the code nor any token is put on a page.
func (s *S) oauthCallback(w http.ResponseWriter, r *http.Request, u *core.User) {
	// the provider sends the browser here from another site, so the same-origin rule of a write cannot hold; the state, single use and kept in this browser's cookie, is what binds it
	if !u.CanDecide() {
		http.Error(w, "Only the owner can connect a tool server.", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	var browser string
	if c, err := r.Cookie(stateCookie); err == nil {
		browser = c.Value
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: "", Path: oauthCallbackPath, MaxAge: -1, HttpOnly: true})
	if e := q.Get("error"); e != "" { // the provider's own refusal: the owner said no, or the client is not allowed
		http.Error(w, "The provider did not connect it: "+url.QueryEscape(e)+". Go back to the tool server and start again.", http.StatusBadRequest)
		return
	}
	name, err := s.ToolServers.FinishConnect(r.Context(), u.ID, q.Get("state"), browser, q.Get("code"))
	if err != nil {
		if name == "" {
			http.Error(w, err.Error(), svc.Code(err))
			return
		}
		s.refuseTool(w, r, u, name, err)
		return
	}
	http.Redirect(w, r, svc.ToolServerHref(name)+"?done=connected", http.StatusSeeOther)
}

// toolConnectPaste saves a refresh token the owner pasted. The value is never shown again.
func (s *S) toolConnectPaste(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "connect a tool server") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if err := s.ToolServers.PasteRefreshToken(r.Context(), u.ID, name, r.PostForm.Get("token")); err != nil {
		s.refuseTool(w, r, u, name, err)
		return
	}
	http.Redirect(w, r, svc.ToolServerHref(name)+"?done=connected", http.StatusSeeOther)
}

// refuseTool shows the server's page with the refusal's words (the server's own page when it exists).
func (s *S) refuseTool(w http.ResponseWriter, r *http.Request, u *core.User, name string, err error) {
	ts, gerr := s.ToolServers.Get(r.Context(), name)
	if gerr != nil {
		http.Error(w, err.Error(), svc.Code(err))
		return
	}
	s.showTool(w, r, u, svc.Code(err), formOfServer(ts), map[string]any{"Refusal": err.Error()})
}
