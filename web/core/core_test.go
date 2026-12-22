package core

import (
	"agent_orchestrator/web/webtest"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

func TestPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil || !strings.HasPrefix(h, "$argon2id$") {
		t.Fatal(h, err)
	}
	if !VerifyPassword("correct horse battery", h) || VerifyPassword("wrong", h) || VerifyPassword("x", "garbage") {
		t.Fatal("verify")
	}
}

func TestTokenSumStable(t *testing.T) {
	tok, sum, _ := NewToken()
	if TokenSum(tok) != sum || len(tok) < 40 || TokenSum(tok[:len(tok)-1]+"A") == sum && tok[len(tok)-1] != 'A' {
		t.Fatal("token")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(3, time.Minute)
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if ok, _ := l.take("k"); !ok {
			t.Fatal("refused early")
		}
	}
	if ok, w := l.take("k"); ok || w <= 0 {
		t.Fatal("should be refused with a wait")
	}
	now = now.Add(61 * time.Second)
	if ok, _ := l.take("k"); !ok {
		t.Fatal("window did not expire")
	}
}

// IP_FREEBIND: binding an address this host does not have (yet) must work.
func TestListenFreebindOnForeignAddress(t *testing.T) {
	ln, err := Listen("192.0.2.77:0")
	if err != nil {
		t.Fatal("freebind listen on a non-local address failed:", err)
	}
	ln.Close()
}

// F15: a database that does not answer is not "no session". Sending a signed-in person to /login (a page) or answering 401 (a post) hides an outage as a logout;
// only "no such session" is that. An outage answers 503 and says so.
func TestADatabaseErrorIsNotNoSession(t *testing.T) {
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := New(pool, 1)
	cookie := &http.Cookie{Name: cookieName, Value: strings.Repeat("a", 40)}
	reach := func(page bool) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/board", nil)
		req.AddCookie(cookie)
		s.Auth(page, func(http.ResponseWriter, *http.Request, *User) { t.Error("the handler ran without a session") })(rec, req)
		return rec
	}
	if rec := reach(true); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("an unknown session on a page must go to /login: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := reach(false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown session on a post must be 401: %d", rec.Code)
	}
	pool.Close() // the database stops answering
	for _, page := range []bool{true, false} {
		rec := reach(page)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "database") {
			t.Fatalf("a database error (page=%v) must be 503 with words, got %d %q", page, rec.Code, rec.Body.String())
		}
	}
}

// LLD 5.2: a database ahead of the binary is ok on /healthz only when the caller's check says every migration above is additive; with no check it is not ok.
func TestHealthzOnADatabaseAheadOfTheBinary(t *testing.T) {
	dsn := dbtest.New(t)
	pool, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := New(pool, 1) // the test database holds every migration, so it is ahead of 1
	get := func() map[string]any {
		rec := httptest.NewRecorder()
		s.healthz(rec, httptest.NewRequest("GET", "/healthz", nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body.String())
		}
		return out
	}
	if out := get(); out["ok"] != false {
		t.Errorf("no SchemaAhead check: want ok false, got %v", out)
	}
	s.SchemaAhead = func(context.Context) (int, error) { return 3, nil }
	if out := get(); out["ok"] != true || out["schema_ahead_additive"] != float64(3) {
		t.Errorf("all additive: want ok true and schema_ahead_additive 3, got %v", out)
	}
	s.SchemaAhead = func(context.Context) (int, error) { return 0, errors.New("breaking") }
	if out := get(); out["ok"] != false {
		t.Errorf("a breaking one: want ok false, got %v", out)
	}
}

// Design 12: permission is one function, true for the owner and false for anyone else, the same for moving, cancelling, re-running and deciding.
func TestOnlyTheOwnerRoleMovesAndDecides(t *testing.T) {
	for role, want := range map[string]bool{"owner": true, "admin": false, "member": false, "viewer": false} {
		u := &User{Role: role}
		if got := u.MoveRole() == "owner"; got != want {
			t.Errorf("%s: moves as owner = %v, want %v", role, got, want)
		}
		if got := u.CanDecide(); got != want {
			t.Errorf("%s: can decide = %v, want %v", role, got, want)
		}
	}
}

func TestEveryPageShowsTheRunningRelease(t *testing.T) {
	s := New(nil, 1)
	s.Version, s.Released, s.Revision = "2.0.3", "2026-11-14", "00db5c60eb5fdfdf006985e2b4250d8863dda55d"
	want := `<footer class="ver" id="version">Paranoia 2.0.3 · released 2026-11-14 · commit 00db5c6</footer>`
	for name, data := range map[string]any{"shell": shellData{}, "login.html": map[string]any{"Title": "Sign in"}} {
		var b strings.Builder
		if err := s.tpl.ExecuteTemplate(&b, name, data); err != nil || strings.Count(b.String(), want) != 1 {
			t.Fatalf("%s: err %v, footer %q not there once in\n%s", name, err, want, b.String())
		}
	}
	s.Version = ""
	if v := s.version(); v != "Paranoia (no release) · commit 00db5c6" {
		t.Fatal(v)
	}
}

// ---- first run (journey 1) ----

func firstRunServer(t *testing.T) (*Server, *http.Client, string, store.FirstRun) {
	t.Helper()
	pool, err := store.Open(context.Background(), dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := New(pool, 1)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return s, &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, ts.URL, store.FirstRun{DB: pool}
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// The printed URL leads to the form without the token in the address bar, the form needs a confirm, the account is made and signed in, and nothing works a second time.
func TestFirstRunCreatesTheOwnerOnceAndKeepsTheTokenOutOfTheUrl(t *testing.T) {
	_, c, base, fr := firstRunServer(t)
	tok, err := fr.Issue(context.Background(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	resp, _ := c.Get(base + "/first-run?token=" + tok)
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/first-run" || strings.Contains(resp.Header.Get("Location"), tok) {
		t.Fatalf("the token must leave the URL: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("the redirect that sets the token cookie must not be cached: %q", resp.Header.Get("Cache-Control"))
	}
	resp, _ = c.Get(base + "/first-run")
	page := body(t, resp)
	for _, want := range []string{"<h1", "Create the owner account", `name="password"`, `name="confirm"`, `type="password"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the first-run page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, tok) {
		t.Fatal("the page holds the token")
	}
	post := func(pw, confirm string) (*http.Response, string) {
		r, err := webtest.PostForm(c, base+"/first-run", url.Values{"login": {"owner"}, "password": {pw}, "confirm": {confirm}})
		if err != nil {
			t.Fatal(err)
		}
		return r, body(t, r)
	}
	if r, b := post("a long enough password", "a different password"); r.StatusCode != 422 || !strings.Contains(b, "not the same") || strings.Contains(b, "a long enough password") {
		t.Fatalf("a mismatch must be refused in words, without echoing the password: %d %s", r.StatusCode, b)
	}
	if r, b := post("short", "short"); r.StatusCode != 422 || !strings.Contains(b, CheckNewPassword("x").Error()+".") {
		t.Fatalf("a short password: %d %s", r.StatusCode, b)
	}
	r, _ := post("a long enough password", "a long enough password")
	if r.StatusCode != 303 || r.Header.Get("Location") != "/board" {
		t.Fatalf("creating the owner must land on /board: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	var signed bool
	for _, ck := range r.Cookies() {
		signed = signed || ck.Name == cookieName && ck.Value != ""
	}
	if !signed {
		t.Fatal("the new owner is not signed in")
	}
	// signed in with that account, and the account is an owner
	if r2, err := webtest.PostForm(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base+"/login", url.Values{"login": {"owner"}, "password": {"a long enough password"}}); err != nil || r2.StatusCode != 303 {
		t.Fatalf("sign in with the new account: %v %v", r2, err)
	}
	// never again
	if r, _ := c.Get(base + "/first-run?token=" + tok); r.StatusCode != 303 || r.Header.Get("Location") != "/login" {
		t.Fatalf("the first-run link works after the owner exists: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if r, _ := c.Get(base + "/first-run"); r.StatusCode != 303 || r.Header.Get("Location") != "/login" {
		t.Fatalf("the first-run page works after the owner exists: %d", r.StatusCode)
	}
	if r, _ := post("another long password", "another long password"); r.StatusCode != 303 || r.Header.Get("Location") != "/login" {
		t.Fatalf("a second account was made: %d", r.StatusCode)
	}
}

func TestFirstRunRefusesAWrongOrExpiredLink(t *testing.T) {
	s, c, base, fr := firstRunServer(t)
	tok, _ := fr.Issue(context.Background(), time.Hour)
	resp, _ := c.Get(base + "/first-run?token=" + strings.Repeat("a", 43))
	if b := body(t, resp); resp.StatusCode != 410 || !strings.Contains(b, "used or has expired") || strings.Contains(b, `name="password"`) {
		t.Fatalf("a wrong token: %d %s", resp.StatusCode, b)
	}
	resp, _ = c.Get(base + "/first-run")
	if b := body(t, resp); resp.StatusCode != 410 || !strings.Contains(b, "Open the link the install printed") || strings.Contains(b, "used or has expired") {
		t.Fatalf("no token at all must say where the link is, not that it expired: %d %s", resp.StatusCode, b)
	}
	s.DB.Exec(context.Background(), `UPDATE ao.first_run_tokens SET expires_at = now() - interval '1 minute'`)
	if resp, _ := c.Get(base + "/first-run?token=" + tok); resp.StatusCode != 410 {
		t.Fatalf("an expired token: %d", resp.StatusCode)
	}
	if resp, _ := webtest.PostForm(c, base+"/first-run", url.Values{"login": {"owner"}, "password": {"a long enough password"}, "confirm": {"a long enough password"}}); resp.StatusCode != 410 {
		t.Fatalf("a post without a working token made an account: %d", resp.StatusCode)
	}
}

// The login page says Paranoia and has a heading, and tells a first visitor where the way in is.
func TestLoginCardNamesParanoiaWithAHeading(t *testing.T) {
	_, c, base, fr := firstRunServer(t)
	resp, _ := c.Get(base + "/login")
	page := body(t, resp)
	if strings.Contains(page, "Agent Orchestrator") || !strings.Contains(page, "<h1") || !strings.Contains(page, "No account exists yet") || !strings.Contains(page, "first-run link") || strings.Contains(page, `name="password"`) || strings.Contains(page, "Sign in") {
		t.Fatalf("with no owner the login page shows only the guidance, no form:\n%s", page)
	}
	store.SetPassword(context.Background(), fr.DB, "owner", "owner", "$argon2id$x")
	resp, _ = c.Get(base + "/login")
	if page := body(t, resp); strings.Contains(page, "first-run link") || strings.Contains(page, "No account exists yet") || strings.Contains(page, "Sign in to continue") || !strings.Contains(page, `name="password"`) || strings.Count(page, "Sign in to Paranoia") != 1 {
		t.Fatalf("the sign-in form: hint stays, or the middle line is back:\n%s", page)
	}
}

// A database that cannot answer is an error page, not "No account exists yet".
func TestLoginPageSaysSoWhenTheOwnerCheckFails(t *testing.T) {
	s, c, base, _ := firstRunServer(t)
	s.DB.Close()
	resp, _ := c.Get(base + "/login")
	if b := body(t, resp); resp.StatusCode != 503 || strings.Contains(b, "No account exists yet") {
		t.Fatalf("db down: %d %s", resp.StatusCode, b)
	}
}

// Behind tailscale serve every request arrives from 127.0.0.1 with the client in X-Forwarded-For: the limiter keys on that client, and only when the peer is loopback.
func TestClientIPIsTheForwardedClientOnlyBehindTheLocalProxy(t *testing.T) {
	req := func(remote, xff string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	for _, c := range []struct{ remote, xff, want string }{
		{"127.0.0.1:5000", "100.64.0.7", "100.64.0.7"},
		{"[::1]:5000", "100.64.0.7", "100.64.0.7"},
		{"127.0.0.1:5000", "6.6.6.6, 100.64.0.7", "100.64.0.7"}, // the proxy's own entry is the last
		{"127.0.0.1:5000", "", "127.0.0.1"},
		{"127.0.0.1:5000", "not-an-ip", "127.0.0.1"},
		{"203.0.113.5:5000", "100.64.0.7", "203.0.113.5"}, // not the proxy: the header is the client's own claim
	} {
		if got := clientIP(req(c.remote, c.xff)); got != c.want {
			t.Errorf("%s xff %q: %q, want %q", c.remote, c.xff, got, c.want)
		}
	}
}

// One client's bad posts do not lock the others out of the first-run page.
func TestFirstRunLimiterIsPerForwardedClient(t *testing.T) {
	_, c, base, _ := firstRunServer(t)
	post := func(ip string) int {
		rq, _ := http.NewRequest("POST", base+"/first-run", strings.NewReader(url.Values{"login": {"owner"}, "password": {"a long enough password"}, "confirm": {"a long enough password"}}.Encode()))
		rq.Header.Set("Origin", base)
		rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rq.Header.Set("X-Forwarded-For", ip)
		r, err := c.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	for i := 0; i < 31; i++ { // no token: each post is a failed attempt of that client
		post("100.1.1.1")
	}
	if got := post("100.1.1.1"); got != 429 {
		t.Fatalf("the noisy client is not blocked: %d", got)
	}
	if got := post("100.1.1.2"); got != 410 {
		t.Fatalf("another client behind the same proxy is locked out: %d", got)
	}
}

// The login that is refused is named in plain words, with a capital.
func TestFirstRunMessagesStartWithACapital(t *testing.T) {
	_, c, base, fr := firstRunServer(t)
	tok, _ := fr.Issue(context.Background(), time.Hour)
	c.Get(base + "/first-run?token=" + tok)
	for login, want := range map[string]string{"bad login!": "The login may use", "system": "That login is taken."} {
		fr.DB.Exec(context.Background(), `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT (name) DO NOTHING`)
		r, _ := webtest.PostForm(c, base+"/first-run", url.Values{"login": {login}, "password": {"a long enough password"}, "confirm": {"a long enough password"}})
		if b := body(t, r); r.StatusCode != 422 || !strings.Contains(b, want) {
			t.Errorf("%q: %d, want %q in:\n%s", login, r.StatusCode, want, b)
		}
	}
}

// The running status turns its ring inside the svg (<g class="spin">), never the svg itself: a turned box is wider than its layout box and made the box at the edge of the card page's right
// column scroll sideways by 3 px (journeys run c).
func TestTheRunningStatusTurnsTheRingNotTheSvg(t *testing.T) {
	s := string(Status("running", 14))
	if strings.Contains(s, `<svg viewBox="0 0 16 16" class="spin"`) || !strings.Contains(s, `<g class="spin">`) {
		t.Errorf("the svg itself turns: %s", s)
	}
}
