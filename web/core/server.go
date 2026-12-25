// Package core is the web shell: auth, sessions, security headers, login, logout, health, the live channel, static files.
package core

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/static"
)

//go:embed templates/*.html
var tplFS embed.FS

const (
	cookieName = "aosid"
	// SessionTTL stands in for settings.session_hours until the settings screen exists (M1.x seeds the row).
	SessionTTL = 720 * time.Hour
	csp        = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
)

// Server holds what the handlers need.
type Server struct {
	DB        *pgxpool.Pool
	SchemaTop int
	Revision  string // commit of the build, shown by /healthz
	Version   string // the release's version (ops/version.sh) and day, in /healthz and the footer of every page; empty in a build of no release
	Released  string
	Engine    func(context.Context) any // engine health for /healthz, nil when this process runs no engine
	// SchemaAhead counts the migrations above SchemaTop and errs when one is not additive (the caller passes store.SchemaAhead). nil: a database ahead of the binary is not ok.
	SchemaAhead func(context.Context) (int, error)
	Mux         *http.ServeMux // screens register their routes here before Handler() is called
	byLogin     *limiter
	byIP        *limiter
	byName      *limiter // every address together: the address a loopback peer forwards is its own claim
	hashes      *hashGate
	tpl         *template.Template
	live        map[string]string       // nav key -> href, set by Live (extend.go)
	ownerOnly   map[string]bool         // nav keys only the owner is shown (LiveOwner)
	sections    map[string][]SectionDef // slot -> sections, set by AddSection
	sealed      bool                    // set by Handler: no registration after it (extend.go)
	css         map[string][]byte       // screen stylesheets, set by Stylesheet
	badges      []badgeDef              // board card badges, set by AddBadges
	sheets      []string
	pane        *PaneDef // set by AddPane
}

// New builds a server.
func New(db *pgxpool.Pool, schemaTop int) *Server {
	s := &Server{DB: db, SchemaTop: schemaTop, Mux: http.NewServeMux(),
		byLogin: newLimiter(5, 10*time.Minute), byIP: newLimiter(30, 10*time.Minute), byName: newLimiter(100, 10*time.Minute), hashes: newHashGate(2, 5*time.Second),
		live: map[string]string{}, sections: map[string][]SectionDef{}, css: map[string][]byte{}}
	s.tpl = template.Must(template.New("").Funcs(funcs).Funcs(template.FuncMap{"version": s.version}).ParseFS(tplFS, "templates/*.html"))
	mux := s.Mux
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("GET /first-run", s.firstRunPage)
	mux.HandleFunc("POST /first-run", s.firstRunPost)
	mux.HandleFunc("POST /logout", s.Auth(false, s.logout))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/board", http.StatusSeeOther) })
	sub, _ := fs.Sub(static.FS, ".")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(sub))))
	mux.HandleFunc("GET /static/screens/{file}", s.screenCSS)
	return s
}

// version is the footer's line: "Paranoia 2.0.3 · released 2026-11-14 · commit 00db5c6".
func (s *Server) version() string {
	c := s.Revision
	if len(c) > 7 {
		c = c[:7]
	}
	if s.Version == "" {
		return "Paranoia (no release) · commit " + c
	}
	return "Paranoia " + s.Version + " · released " + s.Released + " · commit " + c
}

// User is the signed-in person. Role is the database role; MoveRole is what the workflow's moves table is keyed by.
type User struct {
	ID    int64
	Login string
	Role  string
}

// MoveRole maps a login role to the role used in a graph's moves. Design 12: permission is one function, true for the owner and false for anyone else, the same everywhere:
// only the owner role moves, cancels, re-runs and decides. Admin, member and viewer act as nobody (they read).
func (u *User) MoveRole() string {
	if u.Role == "owner" {
		return "owner"
	}
	return ""
}

// CanDecide tells whether the person may pass an owner gate: only the owner role (design 12; the one permission function is true for the owner, false for anyone else).
func (u *User) CanDecide() bool { return u.Role == "owner" }

type ctxKey struct{}

// Handler returns the whole app: the routes of the shell and of every registered screen, behind the security headers and the origin check.
// It seals the registrations (Live, AddSection, Stylesheet): they are read without locks while serving, so a later one panics.
func (s *Server) Handler() http.Handler {
	s.sealed = true
	return s.headers(s.originCheck(s.Mux))
}

func cacheStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		h.ServeHTTP(w, r)
	})
}

// headers sets the security headers on every response, errors included.
func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// originCheck: every write (any method but GET, HEAD, OPTIONS) must say it comes from our own origin (CSRF): an Origin that is this host, or, with no Origin, Sec-Fetch-Site same-origin.
// A browser always sends one of them on a POST; a request with neither is not a browser's and is refused. No route of this server is exempt: the Forgejo webhook is the broker's own
// listener (signature-checked, pkg/broker), and scripts that write here send an Origin header.
func (s *Server) originCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !SameOrigin(r) {
				http.Error(w, "This request does not say it comes from this site (no matching Origin or Sec-Fetch-Site header), so it was not done.", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	if m, ok := data.(map[string]any); ok {
		m["BodyClass"] = "login"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := s.tpl.ExecuteTemplate(w, name, data); err != nil {
		fmt.Fprintln(w, "template error")
	}
}

// Healthz is the whole answer of /healthz: ok and db false when the database does not answer (HTTP 503); Engine is the engine's contract.Health when this process runs one.
// The watchdog (ops/watchdog/ao-watchdog) reads ok and engine.loop_age_s; its test marshals this struct.
type Healthz struct {
	OK           bool   `json:"ok"`
	DB           bool   `json:"db"`
	Schema       int    `json:"schema,omitempty"`
	BinarySchema int    `json:"binary_schema,omitempty"`
	AheadAdd     int    `json:"schema_ahead_additive,omitempty"` // migrations above binary_schema, all additive (a rolled-back binary on a newer database, LLD 5.2)
	Revision     string `json:"revision,omitempty"`
	Version      string `json:"version,omitempty"`
	Released     string `json:"released,omitempty"`
	Engine       any    `json:"engine,omitempty"`
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	v := 0
	if err := s.DB.QueryRow(ctx, `SELECT coalesce(max(version),0) FROM ao.schema_version`).Scan(&v); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(Healthz{OK: false, DB: false})
		return
	}
	out := Healthz{OK: true, DB: true, Schema: v, BinarySchema: s.SchemaTop, Revision: s.Revision, Version: s.Version, Released: s.Released}
	if v > s.SchemaTop { // ao serve started only if every one above is additive; one applied since then that is not makes this binary the wrong one for the database
		out.OK = false
		if s.SchemaAhead != nil {
			n, err := s.SchemaAhead(ctx)
			out.OK, out.AheadAdd = err == nil, n
		}
	}
	if s.Engine != nil {
		out.Engine = s.Engine(ctx)
		if naive.On("plant_health_lie") { // soak plant: /healthz reports an idle engine whatever the database holds
			out.Engine = map[string]any{"loop_age_s": 0.1, "max_overdue_s": 0, "active": 0, "blocked": 0}
		}
	}
	json.NewEncoder(w).Encode(out)
}

// OverHTTPS says whether the browser came over https: directly, or through the proxy on this machine (tailscale serve, or the owner's own), whose X-Forwarded-Proto is trusted only when the
// peer is loopback, as clientIP's header. It decides the Secure mark of a cookie and the scheme of the oauth callback address a page shows; a plain-http tunnel to loopback still signs in.
func OverHTTPS(r *http.Request) bool {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	return r.TLS != nil || (ip != nil && ip.IsLoopback() && r.Header.Get("X-Forwarded-Proto") == "https")
}

// clientIP is the address the limiter counts. Behind `tailscale serve` (checked live 2026-11-20) the peer is always 127.0.0.1 and the client's tailnet address is the one X-Forwarded-For
// carries (the proxy's own entry is the last); that header is trusted only when the peer is loopback, so a direct caller cannot pick its own key.
func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		xs := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if f := net.ParseIP(strings.TrimSpace(xs[len(xs)-1])); f != nil {
			return f.String()
		}
	}
	return h
}

// session looks the cookie up; nil when absent, unknown, revoked or expired. A database that cannot answer is an error, never "no session": a person whose
// session is fine must not be sent to the login page by an outage (review F15).
func (s *Server) session(r *http.Request) (*User, error) {
	c, err := r.Cookie(cookieName)
	if err != nil || len(c.Value) < 20 || len(c.Value) > 100 {
		return nil, nil
	}
	var u User
	err = s.DB.QueryRow(r.Context(), `
		SELECT u.id, u.login, u.role FROM ao.auth_sessions a JOIN ao.users u ON u.id = a.user_id
		WHERE a.token_sha256 = $1 AND a.revoked_at IS NULL AND a.expires_at > now() AND u.disabled_at IS NULL`, TokenSum(c.Value)).Scan(&u.ID, &u.Login, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	s.DB.Exec(r.Context(), `UPDATE ao.auth_sessions SET last_seen_at = now() WHERE token_sha256 = $1 AND last_seen_at < now() - interval '1 minute'`, TokenSum(c.Value))
	return &u, nil
}

const dbDown = "The database is not answering. Nothing is lost; try again in a moment."

// Auth wraps a handler. page=true redirects to /login, page=false answers 401 (live channel, posts).
func (s *Server) Auth(page bool, next func(http.ResponseWriter, *http.Request, *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.session(r)
		if err != nil {
			http.Error(w, dbDown, http.StatusServiceUnavailable)
			return
		}
		if u == nil {
			if page {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			} else {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
			return
		}
		next(w, r, u)
	}
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if u, err := s.session(r); err != nil {
		http.Error(w, dbDown, http.StatusServiceUnavailable)
		return
	} else if u != nil {
		http.Redirect(w, r, "/board", http.StatusSeeOther)
		return
	}
	has, err := store.HasOwner(r.Context(), s.DB) // no owner yet: the page says where the first-run link is, and has no form
	if err != nil {
		http.Error(w, dbDown, http.StatusServiceUnavailable)
		return
	}
	s.render(w, http.StatusOK, "login.html", map[string]any{"Title": map[bool]string{true: "Sign in", false: "Welcome"}[has], "NoOwner": !has})
}

func (s *Server) audit(r *http.Request, actor int64, action, summary string) {
	var sys int64
	if actor == 0 {
		if err := s.DB.QueryRow(r.Context(), `SELECT id FROM ao.actors WHERE kind='system' AND name='system'`).Scan(&sys); err != nil {
			return
		}
		actor = sys
	}
	s.DB.Exec(r.Context(), `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'auth',$2,$3)`, actor, action, summary)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	login := strings.TrimSpace(r.PostForm.Get("login"))
	pw := r.PostForm.Get("password")
	ip := clientIP(r)
	tooMany := func(wait time.Duration) {
		w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
		s.render(w, http.StatusTooManyRequests, "login.html", map[string]any{"Title": "Sign in", "Login": login, "Error": "Too many attempts. Wait a few minutes."})
	}
	giveBack, wait, ok := s.admit(login, ip)
	if !ok {
		tooMany(wait)
		return
	}
	if !s.hashes.enter(r.Context()) {
		giveBack()
		tooMany(s.hashes.wait)
		return
	}
	defer s.hashes.leave()
	var id int64
	var hash string
	err := s.DB.QueryRow(r.Context(), `SELECT id, password_hash FROM ao.users WHERE login = $1 AND disabled_at IS NULL`, login).Scan(&id, &hash)
	known := err == nil
	if !known {
		hash = dummyHash
	}
	if !VerifyPassword(pw, hash) || !known {
		s.audit(r, 0, "auth.login_failed", "failed login for '"+truncate(login, 40)+"' from "+ip)
		s.render(w, http.StatusUnauthorized, "login.html", map[string]any{"Title": "Sign in", "Login": login, "Error": "Wrong login or password."})
		return
	}
	giveBack()
	s.byLogin.reset(signInKey(login, ip))
	if !s.startSession(w, r, id) {
		return
	}
	s.audit(r, id, "auth.login", "login from "+ip)
	http.Redirect(w, r, "/board", http.StatusSeeOther)
}

// startSession signs user id in: a session row and its cookie. false when it could not (the answer is already written).
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, id int64) bool {
	token, sum, err := NewToken()
	if err == nil {
		_, err = s.DB.Exec(r.Context(), `INSERT INTO ao.auth_sessions(token_sha256,user_id,expires_at,user_agent) VALUES ($1,$2,now()+$3::interval,$4)`,
			sum, id, fmt.Sprintf("%d seconds", int(SessionTTL.Seconds())), truncate(r.UserAgent(), 200))
	}
	if err != nil {
		http.Error(w, "internal error", 500)
		return false
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: OverHTTPS(r), MaxAge: int(SessionTTL.Seconds())})
	return true
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, u *User) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.DB.Exec(r.Context(), `UPDATE ao.auth_sessions SET revoked_at = now() WHERE token_sha256 = $1 AND revoked_at IS NULL`, TokenSum(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	for _, name := range []string{PaneCookie, PaneAtCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1})
	}
	s.audit(r, u.ID, "auth.logout", "logout")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func truncate(s string, n int) string {
	return cut.At(s, n)
}

// VersionLine is the footer's line (version), for a page that shows what runs.
func (s *Server) VersionLine() string { return s.version() }

// SameOrigin is the CSRF rule of every write (originCheck), and what the routes that store a secret or start something on the box ask again: the request must say it comes from this
// site, by Origin or by Sec-Fetch-Site.
func SameOrigin(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		return err == nil && u.Host == r.Host
	}
	return r.Header.Get("Sec-Fetch-Site") == "same-origin"
}
