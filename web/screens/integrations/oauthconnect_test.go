package integrations_test

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// oauthFake is the broker's OAuth part as the service sees it: it builds a provider address, remembers what it was given, and holds the pasted token (the test may look, the page may not).
type oauthFake struct {
	mu        sync.Mutex
	redirects []string
	exchanged []string // "server code verifier by"
	stored    []string
}

func (o *oauthFake) AuthURL(_ context.Context, server, redirect, state string) (string, string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.redirects = append(o.redirects, redirect)
	return "https://provider.example/authorize?state=" + url.QueryEscape(state) + "&redirect_uri=" + url.QueryEscape(redirect), "verifier-1", nil
}

func (o *oauthFake) Exchange(_ context.Context, by int64, server, redirect, code, verifier string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.exchanged = append(o.exchanged, server+" "+code+" "+verifier)
	return nil
}

func (o *oauthFake) Store(_ context.Context, by int64, server, token string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stored = append(o.stored, server+" "+token)
	return nil
}

func (s *site) oauthServer(t *testing.T, boss *http.Client, authURL string) {
	t.Helper()
	s.declare(t, "drive", "", domain.ClassBroker, "token_url", "client_id", "client_secret", "refresh_token")
	code, body, _ := s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"drive"}, "transport": {"http"}, "url": {"https://api.example.com/mcp"},
		"sign_in": {"oauth_refresh"}, "broker_cred": {"credentials/drive/refresh_token"}, "auth_url": {authURL}, "scopes": {"drive.readonly offline"}}, true)
	if code != 303 {
		t.Fatalf("add the OAuth server: %d %s", code, body)
	}
}

// The OAuth server's page keeps the authorization URL and scopes as settings of the server, shows the redirect address to register, and offers Connect only once there is an address to go to.
func TestTheOAuthServerPageShowsTheRedirectAddressAndKeepsItsSettings(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.oauthServer(t, boss, "")
	page := s.get(t, boss, "/integrations/tools/drive")
	if !strings.Contains(page, `id="t-connect-go" disabled`) || !strings.Contains(page, s.ts.URL[len("http://"):]+"/integrations/oauth/callback") {
		t.Fatalf("with no authorization URL Connect is off, and the redirect address is on the page:\n%s", page)
	}
	if code, body, _ := s.send(t, boss, "POST", "/integrations/tools", url.Values{"name": {"drive"}, "transport": {"http"}, "url": {"https://api.example.com/mcp"}, "sign_in": {"oauth_refresh"},
		"broker_cred": {"credentials/drive/refresh_token"}, "auth_url": {"http://insecure.example/auth"}}, true); code != 422 || !strings.Contains(html.UnescapeString(body), "https://") {
		t.Fatalf("an authorization URL that is not https: %d %s", code, body)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/tools", url.Values{"name": {"drive"}, "transport": {"http"}, "url": {"https://api.example.com/mcp"}, "sign_in": {"oauth_refresh"},
		"broker_cred": {"credentials/drive/refresh_token"}, "auth_url": {"https://provider.example/authorize"}, "scopes": {"a b"}}, true); code != 303 {
		t.Fatalf("saving the settings: %d", code)
	}
	if page = s.get(t, boss, "/integrations/tools/drive"); strings.Contains(page, `id="t-connect-go" disabled`) || !strings.Contains(page, `value="https://provider.example/authorize"`) || !strings.Contains(page, `value="a b"`) {
		t.Fatalf("the saved settings are not on the page:\n%s", page)
	}
}

func (s *site) startConnect(t *testing.T, boss *http.Client) (state string) {
	t.Helper()
	req, _ := http.NewRequest("POST", s.ts.URL+"/integrations/tools/connect", strings.NewReader(url.Values{"name": {"drive"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.ts.URL)
	resp, err := boss.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 303 || loc.Host != "provider.example" || loc.Query().Get("state") == "" {
		t.Fatalf("Connect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "ao_oauth_state" {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value != loc.Query().Get("state") || !cookie.HttpOnly || cookie.MaxAge != 600 {
		t.Fatalf("the state is kept in an HttpOnly cookie of ten minutes: %+v", cookie)
	}
	return cookie.Value
}

func TestConnectSendsTheBrowserToTheProviderAndTheCallbackSavesOnce(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	s.oauthServer(t, boss, "https://provider.example/authorize")
	state := s.startConnect(t, boss)
	if r := s.oa.redirects; len(r) != 1 || r[0] != s.ts.URL+"/integrations/oauth/callback" {
		t.Fatalf("the redirect address given to the provider: %v", r)
	}
	// a callback with a state that was never started, one with another owner's browser, and one from a member: nothing is traded
	if code, _, _ := s.send(t, boss, "GET", "/integrations/oauth/callback?code=c1&state=forged", nil, false); code != 400 {
		t.Fatalf("a forged state: %d", code)
	}
	state = s.startConnect(t, boss)
	if code, _, _ := s.send(t, guest, "GET", "/integrations/oauth/callback?code=c1&state="+state, nil, false); code != 403 {
		t.Fatalf("a member's callback: %d", code)
	}
	if len(s.oa.exchanged) != 0 {
		t.Fatalf("a refused callback traded %v", s.oa.exchanged)
	}
	// the state of the second start is good once: the first start's state is gone with it only if used; here the second one is used
	code, body, loc := s.send(t, boss, "GET", "/integrations/oauth/callback?code=c1&state="+state, nil, false)
	if code != 303 || loc != "/integrations/tools/drive?done=connected" || strings.Contains(body, "c1") {
		t.Fatalf("the callback: %d %s %s", code, loc, body)
	}
	if len(s.oa.exchanged) != 1 || s.oa.exchanged[0] != "drive c1 verifier-1" {
		t.Fatalf("traded %v", s.oa.exchanged)
	}
	if code, _, _ = s.send(t, boss, "GET", "/integrations/oauth/callback?code=c2&state="+state, nil, false); code != 400 || len(s.oa.exchanged) != 1 {
		t.Fatalf("a replayed state: %d, traded %v", code, s.oa.exchanged)
	}
	if page := s.get(t, boss, "/integrations/tools/drive?done=connected"); !strings.Contains(page, "Connected") {
		t.Fatalf("the page does not say it is connected:\n%s", page)
	}
}

// The state is bound to the browser that started it: a callback without the cookie (another browser, a link an attacker sent) trades nothing.
func TestTheCallbackWantsTheStateCookieOfTheBrowserThatStarted(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.oauthServer(t, boss, "https://provider.example/authorize")
	state := s.startConnect(t, boss)
	other := s.login(t, "boss") // the same owner, another browser: no cookie
	if code, _, _ := s.send(t, other, "GET", "/integrations/oauth/callback?code=c1&state="+state, nil, false); code != 400 || len(s.oa.exchanged) != 0 {
		t.Fatalf("a callback without the cookie: %d, traded %v", code, s.oa.exchanged)
	}
}

// The pasted refresh token goes to the broker and is in no page; a member cannot paste.
func TestAPastedRefreshTokenIsSavedAndNeverShown(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	s.oauthServer(t, boss, "https://provider.example/authorize")
	const tok = "1//refresh-token-value-0123456789"
	code, body, loc := s.send(t, boss, "POST", "/integrations/tools/connect-paste", url.Values{"name": {"drive"}, "token": {tok}}, true)
	if code != 303 || loc != "/integrations/tools/drive?done=connected" || strings.Contains(body, tok) {
		t.Fatalf("paste: %d %s %s", code, loc, body)
	}
	if len(s.oa.stored) != 1 || s.oa.stored[0] != "drive "+tok {
		t.Fatalf("stored %v", s.oa.stored)
	}
	if page := s.get(t, boss, loc); strings.Contains(page, tok) {
		t.Fatal("the page shows the token")
	}
	if code, _, _ := s.send(t, guest, "POST", "/integrations/tools/connect-paste", url.Values{"name": {"drive"}, "token": {tok}}, true); code != 403 || len(s.oa.stored) != 1 {
		t.Fatalf("a member's paste: %d", code)
	}
}
