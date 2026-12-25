package integrations_test

import (
	"context"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// signInBox plays the Claude program with what the real one printed (pkg/service/integrations/testdata/signin): a code gets the token, the question an answer.
type signInBox struct {
	mu     sync.Mutex
	starts int
}

type signInProc struct {
	r     *io.PipeReader
	w     *io.PipeWriter
	login bool
}

func printed(name string) []byte {
	b, err := os.ReadFile("../../../pkg/service/integrations/testdata/signin/" + name + ".txt")
	if err != nil {
		panic(err)
	}
	return []byte(strings.ReplaceAll(string(b), "{TOKEN}", maxToken))
}

func (b *signInBox) Ready(context.Context) error              { return nil }
func (b *signInBox) Cleanup(context.Context) ([]int64, error) { return nil, nil }
func (b *signInBox) Start(_ context.Context, _ string, _ int64, _, _, argv []string) (svc.SignInProcess, error) {
	b.mu.Lock()
	b.starts++
	b.mu.Unlock()
	r, w := io.Pipe()
	p := &signInProc{r: r, w: w, login: argv[0] == "python3"}
	if p.login {
		go w.Write(printed("link"))
	}
	return p, nil
}

func (p *signInProc) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *signInProc) Write(b []byte) (int, error) {
	if p.login {
		go p.w.Write(printed("token"))
	}
	return len(b), nil
}
func (p *signInProc) CloseInput() error {
	go func() { p.w.Write(printed("ask_ok")); p.w.Close() }()
	return nil
}
func (p *signInProc) Wait() (int, error) { return 0, nil }
func (p *signInProc) Close() error       { return p.w.Close() }

func offerSignIn(t *testing.T) {
	old := modules[0].Manifest.Auth
	t.Cleanup(func() { modules[0].Manifest.Auth = old })
	modules[0].Manifest.Auth = slices.Clone(old)
	modules[0].Manifest.Auth[0].SignIn = &domain.SignIn{Hosts: []string{"platform.claude.com"}, Model: "claude-haiku-5-5"}
}

func TestTheOwnerSignsInWithClaude(t *testing.T) {
	offerSignIn(t)
	s := newProvSite(t)
	c, g := s.login(t, "boss"), s.login(t, "guest")
	form := s.get(t, c, "/integrations/providers/new?module=claude")
	if !strings.Contains(form, `id="prov-signin" formaction="/integrations/signin"`) || !strings.Contains(form, "claude setup-token") {
		t.Fatalf("the add form:\n%s", form)
	}
	add := url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "name": {""}, "key": {""}}
	if code, _, _ := s.send(t, g, "POST", "/integrations/signin", add, true); code != 403 {
		t.Fatalf("a member starts a sign-in: %d", code)
	}
	if code, _, _ := s.send(t, c, "POST", "/integrations/signin", add, false); code != 403 || s.box.starts != 0 {
		t.Fatalf("a POST from another site: %d", code)
	}
	code, body, loc := s.send(t, c, "POST", "/integrations/signin", add, true)
	if code != 303 || !regexp.MustCompile(`^/integrations/signin/[0-9a-f]{24}\?module=claude&name=claude-max$`).MatchString(loc) {
		t.Fatalf("start: %d %s %s", code, loc, body)
	}
	until := func(want string) string {
		var p string
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if p = s.get(t, c, loc); strings.Contains(p, want) {
				return p
			}
		}
		t.Fatalf("never %q:\n%s", want, p)
		return p
	}
	page := until(`id="signin-code"`)
	for _, want := range []string{`href="https://claude.com/`, `target="_blank" rel="noopener noreferrer"`, `id="signin-cancel"`, "10 minutes after its start", `hx-swap="none"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the open sign-in lacks %q", want)
		}
	}
	version := regexp.MustCompile(`/state\?v=(\d+)`).FindStringSubmatch(page)[1]
	state := func(v string) (int, string) {
		req := s.ts.URL + signInPart(loc, "/state") + "?v=" + v
		resp, err := c.Get(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("HX-Refresh")
	}
	if code, refresh := state(version); code != 204 || refresh != "" {
		t.Fatalf("nothing changed, yet the page is told to load again: %d %q", code, refresh)
	}
	if code, refresh := state("999"); code != 204 || refresh != "true" {
		t.Fatalf("an old page: %d %q", code, refresh)
	}
	if code, body, _ := s.send(t, c, "POST", signInPart(loc, "/code")+query(loc), url.Values{"code": {"two words"}}, true); code != 422 || strings.Contains(body, "two words") || !strings.Contains(body, "That is not a code") {
		t.Fatalf("a bad code: %d %s", code, body)
	}
	if code, _, _ := s.send(t, g, "POST", signInPart(loc, "/code")+query(loc), url.Values{"code": {"good#x"}}, true); code != 403 {
		t.Fatalf("a member sends a code: %d", code)
	}
	code, body, to := s.send(t, c, "POST", signInPart(loc, "/code")+query(loc), url.Values{"code": {"good#CODE-SECRET"}}, true)
	if code != 303 || to != loc || strings.Contains(body+to, "CODE-SECRET") {
		t.Fatalf("the code: %d %s", code, to)
	}
	var saved string
	for end := time.Now().Add(5 * time.Second); saved == "" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		_, _, saved = s.send(t, c, "GET", loc, nil, true)
	}
	if saved != "/integrations/providers/claude-max?done=signedin" {
		t.Fatalf("after the proof: %q", saved)
	}
	if p, _ := s.provider(t, "claude-max"); !slices.Equal(p.EgressHosts, []string{"api.anthropic.com"}) { // platform.claude.com is for the sign-in only
		t.Fatalf("the hosts recorded for the provider's runs: %v", p.EgressHosts)
	}
	card := s.get(t, c, saved)
	if !strings.Contains(card, "Claude answered with this token.") || strings.Contains(card, maxToken) {
		t.Fatalf("the provider:\n%s", card)
	}
	if got := s.v.vals["providers/claude-max/oauth_token"]; len(got) != 1 || got[0] != maxToken {
		t.Fatalf("the vault: %d", len(got))
	}
	hist, _ := s.uow.Read().History().Recent(context.Background(), 20)
	for _, h := range hist {
		all := h.Summary + string(h.After) + string(h.Before)
		if strings.Contains(all, maxToken) || strings.Contains(all, "CODE-SECRET") {
			t.Fatalf("a secret in the history: %s", all)
		}
	}

	// change the key: the button on the key page, then Cancel
	key := s.get(t, c, "/integrations/providers/claude-max/key")
	if !strings.Contains(key, `id="prov-signin"`) || !strings.Contains(key, `id="prov-key-form"`) {
		t.Fatalf("the key page:\n%s", key)
	}
	code, _, loc = s.send(t, c, "POST", "/integrations/signin", url.Values{"module": {"claude"}, "name": {"claude-max"}, "change": {"1"}}, true)
	if code != 303 {
		t.Fatalf("start for the key: %d", code)
	}
	until(`id="signin-code"`)
	if code, _, _ := s.send(t, c, "POST", signInPart(loc, "/cancel")+query(loc), nil, true); code != 303 {
		t.Fatalf("cancel: %d", code)
	}
	if p := s.get(t, c, loc); !strings.Contains(p, "You cancelled it.") || !strings.Contains(p, `id="signin-again"`) {
		t.Fatalf("after cancel:\n%s", p)
	}
	if p := s.get(t, c, "/integrations/signin/nosuch"); !strings.Contains(p, "no longer open") {
		t.Fatalf("an unknown sign-in:\n%s", p)
	}
}

// signInPart is a sign-in's address with do after its path, without the query; query is the query with its "?".
func signInPart(loc, do string) string {
	path, _, _ := strings.Cut(loc, "?")
	return path + do
}

func query(loc string) string {
	_, q, _ := strings.Cut(loc, "?")
	return "?" + q
}

func TestASignInDropsAReturnAddressOfAnotherSite(t *testing.T) {
	offerSignIn(t)
	s := newProvSite(t)
	c := s.login(t, "boss")
	code, body, loc := s.send(t, c, "POST", "/integrations/signin", url.Values{"module": {"claude"}, "name": {"my-max"}, "next": {"/\t/evil.example/x"}}, true)
	if code != 303 || strings.Contains(loc, "next=") {
		t.Fatalf("start: %d %s %s", code, loc, body)
	}
	if code, _, _ := s.send(t, c, "POST", signInPart(loc, "/cancel")+query(loc), nil, true); code != 303 {
		t.Fatalf("cancel: %d", code)
	}
}

// After a restart the app knows nothing of the sign-in; its page still has the button, and the button starts one for the same provider.
func TestAForgottenSignInOffersToStartAgain(t *testing.T) {
	offerSignIn(t)
	s := newProvSite(t)
	c := s.login(t, "boss")
	code, _, loc := s.send(t, c, "POST", "/integrations/signin", url.Values{"module": {"claude"}, "name": {"my-max"}, "next": {"/inbox"}}, true)
	if code != 303 {
		t.Fatalf("start: %d", code)
	}
	forgotten := "/integrations/signin/000000000000000000000000" + query(loc) // the same address, as a fresh app sees it
	for _, page := range []string{s.get(t, c, forgotten), func() string {
		_, body, _ := s.send(t, c, "POST", signInPart(forgotten, "/code")+query(forgotten), url.Values{"code": {"good#x"}}, true)
		return body
	}()} {
		for _, want := range []string{"no longer open", `id="signin-again"`, `name="module" value="claude"`, `name="name" value="my-max"`, `name="next" value="/inbox"`} {
			if !strings.Contains(page, want) {
				t.Fatalf("the forgotten sign-in lacks %q:\n%s", want, page)
			}
		}
		if strings.Contains(page, `name="change"`) {
			t.Fatal("a new provider is started again as a change of key")
		}
	}
	code, _, again := s.send(t, c, "POST", "/integrations/signin", url.Values{"module": {"claude"}, "name": {"my-max"}, "next": {"/inbox"}}, true)
	if code != 303 || again == loc || query(again) != query(loc) {
		t.Fatalf("start again: %d %s", code, again)
	}
	if code, _, _ := s.send(t, c, "POST", signInPart(again, "/cancel")+query(again), nil, true); code != 303 {
		t.Fatalf("cancel: %d", code)
	}
}
