package integrations_test

// Sign in with Claude against a stand-in box. testdata/signin holds what Claude Code 2.1.311 printed when `setup-token` and the question ran through the app's own commands
// against local stand-ins for Claude's servers (the token is replaced by {TOKEN}).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

var signInToken = "sk-an" + "t-oat01-" + strings.Repeat("Token9_", 14)

func said(t *testing.T, name string) []byte {
	b, err := os.ReadFile("testdata/signin/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.ReplaceAll(string(b), "{TOKEN}", signInToken))
}

type started struct {
	name        string
	by          int64
	hosts, argv []string
	env         []string
	stdin       strings.Builder
	closed      bool
}

type fakeBox struct {
	t        *testing.T
	mu       sync.Mutex
	starts   []*started
	notReady error
	proof    string // the fixture that answers the question; "" never answers
	exit     int
	left     []int64
}

type fakeProc struct {
	b  *fakeBox
	s  *started
	r  *io.PipeReader
	w  *io.PipeWriter
	in chan string
}

func (b *fakeBox) Ready(context.Context) error              { return b.notReady }
func (b *fakeBox) Cleanup(context.Context) ([]int64, error) { return b.left, nil }

func (b *fakeBox) Start(_ context.Context, name string, by int64, hosts, env, argv []string) (integrations.SignInProcess, error) {
	s := &started{name: name, by: by, hosts: hosts, env: env, argv: argv}
	b.mu.Lock()
	b.starts = append(b.starts, s)
	b.mu.Unlock()
	r, w := io.Pipe()
	p := &fakeProc{b: b, s: s, r: r, w: w, in: make(chan string, 16)}
	if argv[0] == "python3" {
		go p.login()
	}
	return p, nil
}

// login plays setup-token: a code starting "good" gives the token, "slash" a redraw of the link first, anything else the refusal.
func (p *fakeProc) login() {
	p.w.Write(said(p.b.t, "link"))
	for line := range p.in {
		switch code := strings.TrimSuffix(line, "\n"); {
		case code == "":
			p.w.Write(said(p.b.t, "link2"))
		case strings.HasPrefix(code, "redraw"):
			p.w.Write(said(p.b.t, "link"))
		case strings.HasPrefix(code, "good"):
			tok := said(p.b.t, "token")
			cut := strings.Index(string(tok), signInToken) + 30 // the output may break inside the token
			p.w.Write(tok[:cut])
			p.w.Write(tok[cut:])
		case strings.Contains(code, "#"):
			p.w.Write(said(p.b.t, "refused"))
		default:
			p.w.Write(said(p.b.t, "invalid"))
		}
	}
}

func (p *fakeProc) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *fakeProc) Write(b []byte) (int, error) {
	p.b.mu.Lock()
	p.s.stdin.Write(b)
	p.b.mu.Unlock()
	if p.s.argv[0] == "python3" {
		p.in <- string(b)
	}
	return len(b), nil
}

func (p *fakeProc) CloseInput() error {
	if proof := p.b.proof; proof != "" {
		go func() { p.w.Write(said(p.b.t, proof)); p.w.Close() }()
	}
	return nil
}
func (p *fakeProc) Wait() (int, error) { return p.b.exit, nil }
func (p *fakeProc) Close() error {
	p.b.mu.Lock()
	defer p.b.mu.Unlock()
	p.s.closed = true
	return p.w.Close()
}

func (b *fakeBox) seen() []*started {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.starts)
}

const owner = int64(1)

func newSignIns(t *testing.T) (*memfake.Store, *fakeVault, *fakeBroker, *fakeBox, *integrations.SignIns) {
	s, v, b, p := newProviders(t)
	m := claudeManifest
	m.Auth = slices.Clone(m.Auth)
	m.Auth[0].SignIn = &domain.SignIn{Hosts: []string{"platform.claude.com", "api.anthropic.com"}, Model: "claude-haiku-5-5"}
	b.modules[mod(b, "claude")].Manifest = m
	box := &fakeBox{t: t, proof: "ask_ok"}
	return s, v, b, box, &integrations.SignIns{Providers: p, Box: box}
}

func await(t *testing.T, s *integrations.SignIns, id string, ok func(integrations.SignInView) bool) integrations.SignInView {
	t.Helper()
	var v integrations.SignInView
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		v, _ = s.View(owner, id)
		if ok(v) {
			return v
		}
	}
	t.Fatalf("the sign-in stays %+v", v)
	return v
}

func inState(state string) func(integrations.SignInView) bool {
	return func(v integrations.SignInView) bool { return v.State == state }
}

// noTrace fails when the history holds one of the secrets.
func noTrace(t *testing.T, s *memfake.Store, v integrations.SignInView, secrets ...string) []domain.HistoryEntry {
	t.Helper()
	h, _ := s.Read().History().Recent(ctx, 50)
	for _, x := range secrets {
		if all := fmt.Sprintf("%+v %+v", h, v); strings.Contains(all, x) {
			t.Fatalf("%q is in the history or the page: %s", x, all)
		}
	}
	return h
}

// A new provider: the link, the code, the token proven and only then saved, with the check saying Claude answered. The token reaches the question on standard input only.
func TestSignInAddsAProvider(t *testing.T) {
	s, v, b, box, in := newSignIns(t)
	id, err := in.Start(ctx, owner, "claude", "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	view := await(t, in, id, inState(integrations.SignInOpen))
	if !strings.HasPrefix(view.Link, "https://claude.com/") || view.Provider != "claude-max" || !view.Adding || view.Minutes != 10 {
		t.Fatalf("the open sign-in: %+v", view)
	}
	if _, ok := in.View(owner+1, id); ok || in.Code(owner+1, id, "goodcode#x") == nil || in.Cancel(owner+1, id) == nil {
		t.Fatal("another person reaches the sign-in")
	}
	for _, bad := range []string{"", "a b c d", "good\ncode", strings.Repeat("g", 1001)} {
		if err := in.Code(owner, id, bad); integrations.Code(err) != 422 || bad != "" && strings.Contains(err.Error(), bad) {
			t.Fatalf("%q as a code: %v", bad, err)
		}
	}
	if len(v.vals) != 0 {
		t.Fatal("written before the code")
	}
	if err := in.Code(owner, id, "goodcode#CODE-SECRET"); err != nil {
		t.Fatal(err)
	}
	done := await(t, in, id, inState(integrations.SignInDone))
	if got := v.vals["providers/claude-max/oauth_token"]; !slices.Equal(got, []string{signInToken}) {
		t.Fatalf("the vault: %d values", len(got))
	}
	l, _ := in.Providers.List(ctx)
	if len(l) != 1 || !l[0].LastCheck.OK || l[0].LastCheck.Text != "Claude answered with this token." {
		t.Fatalf("the provider: %+v", l)
	}
	if !slices.Equal(l[0].EgressHosts, []string{"api.anthropic.com"}) { // the sign-in's extra host is for the sign-in only
		t.Fatalf("the hosts recorded for the provider's runs: %v", l[0].EgressHosts)
	}
	added, _ := s.Read().History().Recent(ctx, 50) // and as the add wrote them, before the check took the module's hosts again
	var rows string
	for _, e := range added {
		rows += string(e.After)
	}
	if !strings.Contains(rows, `"egress_hosts":["api.anthropic.com"]`) {
		t.Fatalf("the hosts the add recorded: %s", rows)
	}
	if len(b.calls) != 0 {
		t.Fatalf("the form check ran over the proof: %v", b.calls)
	}
	h := noTrace(t, s, done, signInToken, "CODE-SECRET")
	if h[0].Action != "provider.signin" || h[0].Actor != owner || !strings.Contains(h[0].Summary, "signed in") {
		t.Fatalf("history: %+v", h)
	}
	starts := box.seen()
	if len(starts) != 2 || !starts[0].closed || !starts[1].closed {
		t.Fatalf("containers: %d", len(starts))
	}
	login, proof := starts[0], starts[1]
	if !slices.Equal(login.hosts, []string{"platform.claude.com", "api.anthropic.com"}) || !slices.Equal(proof.hosts, []string{"api.anthropic.com"}) || login.by != owner {
		t.Fatalf("hosts: %v %v", login.hosts, proof.hosts)
	}
	if strings.Contains(strings.Join(append(proof.argv, proof.env...), " "), signInToken) || proof.stdin.String() != signInToken+"\n" {
		t.Fatal("the token is not handed over on standard input only")
	}
	if !slices.Contains(proof.env, "CLAUDE_CODE_MAX_RETRIES=3") || !slices.Contains(proof.argv, "claude-haiku-5-5") {
		t.Fatalf("the question: %v %v", proof.argv, proof.env)
	}
}

// Change the key: a refused code gets a new link and the next code works; the token is the key's next version.
func TestSignInAfterARefusedCodeRotatesTheKey(t *testing.T) {
	_, v, b, _, in := newSignIns(t)
	if _, err := in.Providers.Add(ctx, owner, "claude", "", "", "sk-an"+"t-oat01-old"); err != nil {
		t.Fatal(err)
	}
	b.checkOK = false
	id, err := in.Start(ctx, owner, "", "claude-max", true, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"wrong#code", "nohashcode"} {
		open := await(t, in, id, inState(integrations.SignInOpen))
		if err := in.Code(owner, id, code); err != nil {
			t.Fatal(err)
		}
		again := await(t, in, id, func(v integrations.SignInView) bool {
			return v.State == integrations.SignInOpen && v.Version > open.Version+1
		})
		if !strings.Contains(again.Note, "did not accept that code") || again.Link == "" {
			t.Fatalf("after %q: %+v", code, again)
		}
	}
	if err := in.Code(owner, id, "redraw-only"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if x, _ := in.View(owner, id); x.State != integrations.SignInAnswering || in.Code(owner, id, "goodcode#x") == nil {
		t.Fatalf("a redraw reopened the field: %+v", x)
	}
	in.Cancel(owner, id)
	id, _ = in.Start(ctx, owner, "", "claude-max", true, "")
	await(t, in, id, inState(integrations.SignInOpen))
	in.Code(owner, id, "goodcode#x")
	await(t, in, id, inState(integrations.SignInDone))
	if got := v.vals["providers/claude-max/oauth_token"]; len(got) != 2 || got[1] != signInToken {
		t.Fatalf("the vault: %d values", len(got))
	}
}

// Every way it can end without a proven token leaves the vault and the providers as they were, says why, removes the containers and writes a history row.
func TestSignInThatEndsSavesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		proof, want string
		exit        int
		act         func(*integrations.SignIns, string)
	}{
		"refused token":  {proof: "ask_refused", exit: 1, want: "Claude refused the token (401). Nothing was saved."},
		"usage limit":    {proof: "answer_429", exit: 1, want: "usage limit (429)"},
		"no connection":  {proof: "answer_offline", exit: 1, want: "could not be reached"},
		"no answer":      {proof: "answer_none", exit: 2, want: "gave no answer (exit 2)"},
		"never answers":  {want: "did not answer within 1 seconds"},
		"the time limit": {want: "No code was accepted within", act: func(*integrations.SignIns, string) {}},
		"cancelled":      {want: "You cancelled it.", act: func(s *integrations.SignIns, id string) { s.Cancel(owner, id) }},
		"replaced":       {want: "Another sign-in was started", act: func(s *integrations.SignIns, _ string) { s.Start(ctx, owner, "claude", "other", false, "") }},
	} {
		t.Run(name, func(t *testing.T) {
			s, v, _, box, in := newSignIns(t)
			box.proof, box.exit, in.ProofLimit = c.proof, c.exit, 100*time.Millisecond
			if name == "the time limit" {
				in.Limit = 100 * time.Millisecond
			}
			id, err := in.Start(ctx, owner, "claude", "", false, "")
			if err != nil {
				t.Fatal(err)
			}
			await(t, in, id, func(v integrations.SignInView) bool { return v.Link != "" || v.State == integrations.SignInEnded })
			if c.act != nil {
				c.act(in, id)
			} else if err := in.Code(owner, id, "goodcode#CODE-SECRET"); err != nil {
				t.Fatal(err)
			}
			end := await(t, in, id, inState(integrations.SignInEnded))
			if !strings.Contains(end.Words, c.want) || end.Link != "" {
				t.Fatalf("%q, want %q", end.Words, c.want)
			}
			if l, _ := s.Read().Providers().List(ctx); len(l) != 0 || len(v.vals) != 0 {
				t.Fatalf("something was saved: %+v", l)
			}
			h := noTrace(t, s, end, signInToken, "CODE-SECRET")
			if len(h) == 0 || !strings.Contains(h[len(h)-1].Summary+h[0].Summary, "no token saved") {
				t.Fatalf("history: %+v", h)
			}
			if first := box.seen()[0]; !first.closed {
				t.Fatal("the container is left")
			}
		})
	}
}

// A vault write that fails after a good proof says that the token is not saved.
func TestSignInWhoseSaveFails(t *testing.T) {
	_, v, _, _, in := newSignIns(t)
	v.fail = fmt.Errorf("sealed")
	id, _ := in.Start(ctx, owner, "claude", "", false, "")
	await(t, in, id, inState(integrations.SignInOpen))
	in.Code(owner, id, "goodcode#x")
	end := await(t, in, id, inState(integrations.SignInEnded))
	if !strings.Contains(end.Words, "not saved") || !strings.Contains(end.Words, "sign in again") || strings.Contains(end.Words, signInToken) {
		t.Fatalf("%q", end.Words)
	}
}

// What is refused before anything starts, and the history rows of what a restart ended.
func TestSignInRefusalsAndCleanup(t *testing.T) {
	s, _, b, box, in := newSignIns(t)
	refused := func(code int, module, name string, change bool) {
		t.Helper()
		if _, err := in.Start(ctx, owner, module, name, change, ""); integrations.Code(err) != code {
			t.Errorf("%s %q: want %d, got %v", module, name, code, err)
		}
	}
	refused(422, "fake-provider", "", false)
	refused(422, "claude", "Not A Name", false)
	refused(404, "", "nosuch", true)
	s.PutSetting("egress_never_hosts", `["platform.claude.com"]`)
	refused(422, "claude", "", false)
	s.PutSetting("egress_never_hosts", `[]`)
	box.notReady = fmt.Errorf("no harness")
	refused(503, "claude", "", false)
	box.notReady = nil
	if _, err := in.Providers.Add(ctx, owner, "claude", "", "", "sk-an"+"t-oat01-old"); err != nil {
		t.Fatal(err)
	}
	refused(409, "claude", "", false)
	b.modules = nil
	if len(box.seen()) != 0 {
		t.Fatal("a refused sign-in started a container")
	}
	box.left = []int64{owner}
	if err := in.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	h, _ := s.Read().History().Recent(ctx, 1)
	if h[0].Action != "provider.signin" || !strings.Contains(h[0].Summary, "Paranoia restarted") {
		t.Fatalf("history: %+v", h)
	}
}

// A provider that keeps an API key is not signed in to, neither at the start nor when it became one while the sign-in was open: its key stays.
func TestSignInIsRefusedForAnAPIKeyProvider(t *testing.T) {
	s, v, _, box, in := newSignIns(t)
	key := "sk-an" + "t-api03-the-key"
	if _, err := in.Providers.Add(ctx, owner, "claude", domain.AuthAnthropicKey, "my-api", key); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Start(ctx, owner, "claude", "my-api", true, ""); integrations.Code(err) != 422 {
		t.Fatalf("want 422, got %v", err)
	}
	if len(box.seen()) != 0 {
		t.Fatal("a refused sign-in started a container")
	}
	id, err := in.Start(ctx, owner, "claude", "later", false, "")
	if err != nil {
		t.Fatal(err)
	}
	await(t, in, id, inState(integrations.SignInOpen))
	if _, err := in.Providers.Add(ctx, owner, "claude", domain.AuthAnthropicKey, "later", key); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Read().Providers().Get(ctx, "later")
	if err := in.Code(owner, id, "goodcode#x"); err != nil {
		t.Fatal(err)
	}
	await(t, in, id, inState(integrations.SignInEnded))
	if got := v.vals[p.Key.Name]; len(got) != 1 || got[0] != key {
		t.Fatalf("the API key is replaced: %q", v.vals[p.Key.Name])
	}
}

// The same for a sign-in that changes a key: the refusal at save time, after the provider was added again with an API key.
func TestSignInKeepsTheKeyOfAProviderThatBecameAPIKey(t *testing.T) {
	s, v, _, _, in := newSignIns(t)
	if _, err := in.Providers.Add(ctx, owner, "claude", "", "mine", "sk-an"+"t-oat01-old"); err != nil {
		t.Fatal(err)
	}
	id, err := in.Start(ctx, owner, "claude", "mine", true, "")
	if err != nil {
		t.Fatal(err)
	}
	await(t, in, id, inState(integrations.SignInOpen))
	if err := in.Providers.Remove(ctx, owner, "mine"); err != nil {
		t.Fatal(err)
	}
	key := "sk-an" + "t-api03-the-key"
	if _, err := in.Providers.Add(ctx, owner, "claude", domain.AuthAnthropicKey, "mine", key); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Read().Providers().Get(ctx, "mine")
	if err := in.Code(owner, id, "goodcode#x"); err != nil {
		t.Fatal(err)
	}
	end := await(t, in, id, inState(integrations.SignInEnded))
	if got := v.vals[p.Key.Name]; len(got) == 0 || got[len(got)-1] != key || !strings.Contains(end.Words, "nothing was saved") {
		t.Fatalf("the API key: %q, %q", got, end.Words)
	}
}

// flakyAfterSave fails the first unit of work after the vault has the token: recording the check.
type flakyAfterSave struct {
	domain.UnitOfWork
	v      *fakeVault
	failed bool
}

func (f *flakyAfterSave) Do(ctx context.Context, fn func(context.Context, domain.Repos) error) error {
	if len(f.v.vals) > 0 && !f.failed {
		f.failed = true
		return errors.New("the database is gone")
	}
	return f.UnitOfWork.Do(ctx, fn)
}

// A token that reached the vault is never said to be unsaved, on the page or in the history, when only what followed failed; starting again is then for that provider's key.
func TestSignInThatSavesButCannotRecordTheCheck(t *testing.T) {
	s, v, _, _, in := newSignIns(t)
	in.Providers.UoW = &flakyAfterSave{UnitOfWork: in.Providers.UoW, v: v}
	id, err := in.Start(ctx, owner, "claude", "", false, "")
	if err != nil {
		t.Fatal(err)
	}
	await(t, in, id, inState(integrations.SignInOpen))
	if err := in.Code(owner, id, "goodcode#x"); err != nil {
		t.Fatal(err)
	}
	end := await(t, in, id, inState(integrations.SignInEnded))
	h := noTrace(t, s, end, signInToken)
	if p, err := in.Providers.List(ctx); err != nil || !slices.Equal(p[0].EgressHosts, []string{"api.anthropic.com"}) { // no check has rewritten them here
		t.Fatalf("the hosts recorded for the provider's runs: %+v %v", p, err)
	}
	if !strings.HasPrefix(end.Words, "The token is saved, but") || end.Adding || len(v.vals["providers/claude-max/oauth_token"]) != 1 {
		t.Fatalf("the page: %+v", end)
	}
	var said string
	for _, e := range h {
		if e.Action == "provider.signin" {
			said = e.Summary
		}
	}
	if !strings.Contains(said, "saved the token, but did not finish") || strings.Contains(said, "no token saved") {
		t.Fatalf("the history: %q", said)
	}
}
