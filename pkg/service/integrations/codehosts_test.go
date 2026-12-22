package integrations_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

// fakeHosts is the broker as the code hosts service sees it. The answers are set per test; calls records each call (host verb, or project verb).
type fakeHosts struct {
	modules []domain.CodeHostModule
	check   domain.HostCheckAnswer
	repos   domain.RepoListAnswer
	health  string // the health answer's JSON
	hook    domain.WebhookAnswer
	hookErr error
	callErr error
	calls   []string
	made    domain.RepoCreateAnswer // repo_create's answer
	madeIn  []map[string]any        // repo_create's inputs
}

func (b *fakeHosts) CodeHostModules(ctx context.Context) ([]domain.CodeHostModule, error) {
	return b.modules, nil
}

func (b *fakeHosts) HostCall(ctx context.Context, host, verb string, in map[string]any) ([]byte, error) {
	b.calls = append(b.calls, host+" "+verb)
	if b.callErr != nil {
		return nil, b.callErr
	}
	if verb == "repo_create" {
		b.madeIn = append(b.madeIn, in)
		return json.Marshal(b.made)
	}
	if verb == "repo_list" {
		return json.Marshal(b.repos)
	}
	return json.Marshal(b.check)
}

func (b *fakeHosts) ProjectCall(ctx context.Context, slug, verb string, in map[string]any) ([]byte, error) {
	b.calls = append(b.calls, slug+" "+verb)
	return []byte(b.health), nil
}

func (b *fakeHosts) Webhook(ctx context.Context, slug string) ([]byte, error) {
	b.calls = append(b.calls, slug+" webhook")
	if b.hookErr != nil {
		return nil, b.hookErr
	}
	return json.Marshal(b.hook)
}

var fjConfig = domain.HostConfig{URLKey: "forgejo_url", RepoKey: "repo", TokenEnv: "FORGEJO_TOKEN", Title: "Forgejo"}

func newHosts(t *testing.T) (*memfake.Store, *fakeVault, *fakeHosts, *integrations.CodeHosts) {
	s := memfake.New(1)
	v := &fakeVault{vals: map[string][]string{}}
	b := &fakeHosts{modules: []domain.CodeHostModule{{Name: "forgejo", HostConfig: fjConfig, Verbs: []string{"manifest", "health", "host_check", "repo_list", "webhook", "repo_create"}}, {Name: "broken", Err: "garbage"}},
		repos:  domain.RepoListAnswer{Repos: []domain.RepoChoice{{Repo: "acme/app", Push: true, DefaultBranch: "main"}, {Repo: "a/b", Push: true, DefaultBranch: "main"}, {Repo: "owner1/app1", Push: true, DefaultBranch: "main"}}},
		made:   domain.RepoCreateAnswer{OK: true, Repo: "paranoia-bot/acc1", Created: true, DefaultBranch: "main", Detail: "made"},
		check:  domain.HostCheckAnswer{OK: true, APIVersion: "15.0.11", BotLogin: "paranoia-bot", Scopes: []string{"read:user"}, Text: "Forgejo 15.0.11 answers; the token is the bot paranoia-bot."},
		health: `{"ok":true,"problems":[],"points":{"repository":"ok","write access":"ok","base branch":"ok"}}`,
		hook:   domain.WebhookAnswer{OK: true, Created: true, ID: 7, Detail: "made the webhook"}}
	at := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	return s, v, b, &integrations.CodeHosts{UoW: s, Broker: b, Vault: v, GlobalMount: "agent_orchestrator", Now: func() time.Time { return at }}
}

func refusedCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil || integrations.Code(err) != want {
		t.Fatalf("want a %d refusal, got %v", want, err)
	}
}

// Register: the row, the token's credential (tool, connector only, shared, <mount>/codehosts/<name>#token), a history row with no value, the vault write, then host_check,
// whose bot and scopes are kept. The token is never in a row or the history.
func TestRegisterACodeHost(t *testing.T) {
	s, v, b, svc := newHosts(t)
	got, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030/", Token: "fj-secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	h := got.Host
	if h.Name != "forgejo" || h.APIURL != "http://127.0.0.1:3030" || h.WebURL != h.APIURL || h.HostConfig != fjConfig || h.Token == nil || h.Token.Name != "codehosts/forgejo/token" ||
		h.Token.Class != domain.ClassTool || !h.Token.ConnectorOnly || h.Token.Vault.FullPath() != "agent_orchestrator/codehosts/forgejo" || h.Token.Vault.Field != "token" {
		t.Fatalf("host %+v token %+v", h, h.Token)
	}
	if !slices.Equal(v.vals["codehosts/forgejo/token"], []string{"fj-secret-token"}) || !got.Check.OK || !slices.Equal(b.calls, []string{"forgejo host_check"}) {
		t.Fatalf("vault %v check %+v calls %v", v.vals, got.Check, b.calls)
	}
	stored, _ := svc.Get(ctx, "forgejo")
	if stored.Bot != "paranoia-bot" || !slices.Equal(stored.Scopes, []string{"read:user"}) || !stored.LastCheck.OK || !strings.Contains(stored.LastCheck.Text, "paranoia-bot") {
		t.Fatalf("the kept check %+v", stored)
	}
	hs, _ := s.Read().History().Recent(ctx, 10)
	if len(hs) != 1 || hs[0].Action != "codehost.registered" || strings.Contains(hs[0].Summary+string(hs[0].After), "fj-secret-token") {
		t.Fatalf("history %+v", hs)
	}
	l, _ := svc.List(ctx)
	if len(l) != 1 || l[0].Token.Value.Version != 1 {
		t.Fatalf("list: the token's version: %+v", l)
	}
}

// What Register refuses, each in words, with nothing registered: a bad name, an address with a path or plain http off this box, no token, a module that is not installed or
// is broken, a name that exists with a token.
func TestRegisterRefusals(t *testing.T) {
	_, _, _, svc := newHosts(t)
	for _, c := range []struct {
		r    integrations.Registration
		code int
	}{
		{integrations.Registration{Module: "forgejo", Name: "Bad Name", URL: "http://127.0.0.1:3030", Token: "t"}, 422},
		{integrations.Registration{Module: "forgejo", URL: "https://codeberg.org/api/v1", Token: "t"}, 422},
		{integrations.Registration{Module: "forgejo", URL: "http://forgejo.lan:3000", Token: "t"}, 422},
		{integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: " "}, 422},
		{integrations.Registration{Module: "gitlab", URL: "https://gitlab.com", Token: "t"}, 422},
		{integrations.Registration{Module: "broken", URL: "https://x.example", Token: "t"}, 409},
	} {
		_, err := svc.Register(ctx, 1, c.r)
		refusedCode(t, err, c.code)
	}
	if l, _ := svc.List(ctx); len(l) != 0 {
		t.Fatalf("a refused registration left %+v", l)
	}
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t2"})
	refusedCode(t, err, 422)
}

// GitHub registers as Forgejo does, from what its module says: an empty address is the module's public one, the API address follows from the module's rule, a fine-grained
// token's scopes are kept as not readable (nil); a Forgejo with an empty address is refused, its module naming no public address.
func TestRegisterAGitHubFromItsModule(t *testing.T) {
	_, _, b, svc := newHosts(t)
	gh := domain.HostConfig{URLKey: "api_url", RepoKey: "repo", TokenEnv: "GITHUB_TOKEN", WebURLKey: "web_url", Title: "GitHub", DefaultWebURL: "https://github.com",
		DefaultAPIURL: "https://api.github.com", APIPath: "/api/v3"}
	b.modules = append(b.modules, domain.CodeHostModule{Name: "github", HostConfig: gh, Verbs: []string{"manifest", "health", "host_check", "repo_list"}})
	b.check = domain.HostCheckAnswer{OK: true, BotLogin: "acme-bot", Scopes: nil, Text: "GitHub answers; the token is the bot acme-bot. fine-grained token"}
	got, err := svc.Register(ctx, 1, integrations.Registration{Module: "github", Token: "gh-secret-token"})
	if err != nil || got.Host.Name != "github" || got.Host.WebURL != "https://github.com" || got.Host.APIURL != "https://api.github.com" || got.Host.HostConfig != gh || !got.Check.OK {
		t.Fatalf("%v %+v", err, got)
	}
	if h, _ := svc.Get(ctx, "github"); h.Bot != "acme-bot" || h.Scopes != nil {
		t.Fatalf("the bot and the fine-grained token's scopes: %q %v", h.Bot, h.Scopes)
	}
	got, err = svc.Register(ctx, 1, integrations.Registration{Module: "github", Name: "github-corp", URL: "https://git.corp.example/", Token: "t"})
	if err != nil || got.Host.APIURL != "https://git.corp.example/api/v3" {
		t.Fatalf("an Enterprise server: %v %+v", err, got.Host)
	}
	_, err = svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", Token: "t"})
	refusedCode(t, err, 422)
}

// A host registered before its module named a title (the migrated forgejo row keeps the host_config it was given) reads as the module says now: one rule, domain.KindOf.
func TestTheKindIsTheModulesTitleNow(t *testing.T) {
	s, _, b, svc := newHosts(t)
	b.modules[0].HostConfig.Title = ""
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	b.modules[0].HostConfig.Title = "Forgejo" // the module, updated since
	s.PutProject("acc2")
	got, err := svc.PickForProject(ctx, 1, "acc2", "forgejo", "acme/app", "main")
	if err != nil || !strings.Contains(got.WebhookText, "Webhook: Forgejo calls Paranoia") {
		t.Fatalf("%v %q", err, got.WebhookText)
	}
	h, _ := svc.Get(ctx, "forgejo")
	if h.HostConfig.Title != "" || domain.KindOf(nil, h) != "forgejo" || domain.KindOf(b.modules, h) != "Forgejo" {
		t.Fatalf("stored %q; KindOf without and with the registry", h.HostConfig.Title)
	}
}

// The migration's forgejo row has no token: the owner sets one on its card (the credential is declared then), and the install's registration of the bundled host, whose token
// is already in the vault, gives it the token too, and kept on a second run.
func TestATokenlessHostGetsItsToken(t *testing.T) {
	s, v, b, svc := newHosts(t)
	if err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		_, err := r.CodeHosts().Register(ctx, 1, domain.CodeHost{Name: "forgejo", Module: "forgejo", WebURL: "http://127.0.0.1:3030", APIURL: "http://127.0.0.1:3030", Bundled: true, HostConfig: fjConfig})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Check(ctx, "forgejo")
	refusedCode(t, err, 409)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Bundled: true, TokenInVault: true}); err != nil {
		t.Fatal(err)
	}
	h, _ := svc.Get(ctx, "forgejo")
	if h.Token == nil || h.Token.Name != "codehosts/forgejo/token" || len(v.vals) != 0 || h.Bot != "paranoia-bot" {
		t.Fatalf("the install's registration: %+v %v", h, v.vals)
	}
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Bundled: true, TokenInVault: true}); err != nil {
		t.Fatalf("the install run again: %v", err)
	}
	c, err := svc.SetToken(ctx, 1, "forgejo", "rotated")
	if err != nil || !c.OK || !slices.Equal(v.vals["codehosts/forgejo/token"], []string{"rotated"}) {
		t.Fatalf("rotate: %v %+v %v", err, c, v.vals)
	}
	if n := strings.Count(strings.Join(b.calls, ","), "host_check"); n != 2 {
		t.Fatalf("checks %v", b.calls)
	}
}

// A check that the host refuses, or that does not run, is kept in words; the host stays.
func TestAFailedCheckIsKeptInWords(t *testing.T) {
	_, _, b, svc := newHosts(t)
	b.check = domain.HostCheckAnswer{OK: false, Problems: []string{"Forgejo refused the token (401)"}}
	got, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "bad"})
	if err != nil || got.Check.OK || got.Check.Detail != "Forgejo refused the token (401)" || got.Check.Class != domain.ClassAuth || strings.Contains(got.Check.Text, "401") {
		t.Fatalf("%v %+v", err, got.Check)
	}
	b.callErr = errors.New("the broker did not answer")
	c, _ := svc.Check(ctx, "forgejo")
	if h, _ := svc.Get(ctx, "forgejo"); c.OK || h.LastCheck.Class != domain.ClassInternal || !strings.Contains(h.LastCheck.Detail, "the broker did not answer") || strings.Contains(h.LastCheck.Text, "broker") {
		t.Fatalf("%+v %+v", c, h.LastCheck)
	}
}

// A project with a hand-made forgejo config matches the registered host at its address; "Use code host forgejo instead" assigns it with the same repository and base: the row
// keeps every hand-made key, the host's token is not added over the project's own, the health runs, the webhook is made with the managed secret, and both are kept in words.
func TestUseCodeHostInsteadKeepsTheHandMadeConfig(t *testing.T) {
	s, _, b, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("alpha")
	hand := map[string]any{"forgejo_url": "http://127.0.0.1:3030", "repo": "owner1/app1", "secrets": map[string]any{"FORGEJO_TOKEN": "projects/alpha/forgejo-token/token"}}
	s.PutConnector("alpha", "forgejo", hand)
	pc, err := svc.Project(ctx, "alpha")
	if err != nil || pc.Host != nil || pc.Match == nil || pc.Match.Name != "forgejo" || pc.HandRepo != "owner1/app1" || pc.HandTk != "projects/alpha/forgejo-token/token" {
		t.Fatalf("by hand: %v %+v", err, pc)
	}
	got, err := svc.UseHostInstead(ctx, 1, "alpha")
	if err != nil || !got.HealthOK || !got.Webhook || !strings.Contains(got.WebhookText, "Forgejo calls Paranoia when CI ends") {
		t.Fatalf("%v %+v", err, got)
	}
	pc, _ = svc.Project(ctx, "alpha")
	if pc.Host == nil || pc.Host.Name != "forgejo" || pc.Repo != "owner1/app1" || !reflect.DeepEqual(pc.Config, hand) || pc.Webhook == nil || !*pc.Webhook {
		t.Fatalf("assigned: %+v", pc)
	}
	if h, _ := svc.Get(ctx, "forgejo"); h.WebhookSecret == nil || h.WebhookSecret.Name != domain.WebhookSecretName || h.WebhookSecret.Class != domain.ClassManaged || !slices.Equal(h.Hooked, []string{"alpha"}) {
		t.Fatalf("the webhook secret: %+v", h.WebhookSecret)
	}
	if !slices.Contains(b.calls, "alpha health") || !slices.Contains(b.calls, "alpha webhook") {
		t.Fatalf("calls %v", b.calls)
	}
	hs, _ := s.Read().History().Recent(ctx, 1)
	if hs[0].Action != "project.code_host" || !strings.Contains(hs[0].Summary, "was configured by hand: forgejo") {
		t.Fatalf("history %+v", hs[0])
	}
	_, err = svc.UseHostInstead(ctx, 1, "alpha")
	refusedCode(t, err, 409)
	if err := svc.ConfigureByHand(ctx, 1, "alpha"); err != nil {
		t.Fatal(err)
	}
	if pc, _ = svc.Project(ctx, "alpha"); pc.Host != nil || !reflect.DeepEqual(pc.Config, hand) || pc.Connector != "forgejo" {
		t.Fatalf("back by hand: %+v", pc)
	}
}

// A new project picks a host and a repository: the config gets the host keys for a rollback (address, repository, the host token's name) and the base; a failed health is
// saved and said; a refused webhook leaves the project poll-only with the host's words; the host with a project is removed with the project set back to its connector by hand, and its token's entry.
func TestPickForProjectAndPollOnly(t *testing.T) {
	s, v, b, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("acc1")
	b.health = `{"ok":false,"problems":["the repository acme/app cannot be read with the token: HTTP 404"],"points":{"repository":"bad"}}`
	b.hook = domain.WebhookAnswer{OK: false, Detail: "Forgejo lets only an admin of acme/app manage its webhooks"}
	got, err := svc.PickForProject(ctx, 1, "acc1", "forgejo", "acme/app", "main")
	if err != nil || got.HealthOK || !strings.Contains(got.Health, "cannot be read") || got.Webhook || !strings.Contains(got.WebhookText, "admin") || !strings.Contains(got.WebhookText, "next look") {
		t.Fatalf("%v %+v", err, got)
	}
	pc, _ := svc.Project(ctx, "acc1")
	want := map[string]any{"base": "main", "forgejo_url": "http://127.0.0.1:3030", "repo": "acme/app", "secrets": map[string]any{"FORGEJO_TOKEN": "codehosts/forgejo/token"}}
	if pc.Host == nil || pc.Connector != "forgejo" || !reflect.DeepEqual(pc.Config, want) || pc.Webhook == nil || *pc.Webhook || !strings.Contains(pc.WebhookText, "admin") {
		t.Fatalf("picked: %+v", pc)
	}
	for _, bad := range [][3]string{{"forgejo", "no-slash", ""}, {"forgejo", "a/b", "x..y"}, {"nope", "a/b", ""}} {
		_, err := svc.PickForProject(ctx, 1, "acc1", bad[0], bad[1], bad[2])
		if err == nil {
			t.Fatalf("%v was taken", bad)
		}
	}
	pl, err := svc.Removal(ctx, "forgejo")
	if err != nil || len(pl.Holders) != 1 || pl.Holders[0].Needs != domain.ObjCodeHost || pl.Holders[0].Name != "acc1" || len(pl.Choices[domain.ObjCodeHost]) != 0 {
		t.Fatalf("the plan: %+v %v", pl, err)
	}
	if err := svc.Remove(ctx, 1, "forgejo"); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "needs another code host") { // a project on it keeps working only on a host
		t.Fatalf("a project on the host, no other host picked: %v", err)
	}
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3031", Name: "second", Token: "t2"}); err != nil {
		t.Fatal(err)
	}
	b.hook = domain.WebhookAnswer{OK: true, Created: true, ID: 8, Detail: "made the webhook"}
	b.health = `{"ok":true,"problems":[],"points":{"repository":"ok","write access":"ok","base branch":"ok"}}`
	if err := svc.RemoveWith(ctx, 1, "forgejo", domain.Replacements{domain.ObjCodeHost: "forgejo"}); integrations.Code(err) != 422 {
		t.Fatalf("the host itself as the replacement: %v", err)
	}
	if err := svc.RemoveWith(ctx, 1, "forgejo", domain.Replacements{domain.ObjCodeHost: "second"}); err != nil { // the project moves to the host picked, on its repository, then the host goes
		t.Fatal(err)
	}
	if pc, _ := svc.Project(ctx, "acc1"); pc.Host == nil || pc.Host.Name != "second" || pc.Repo != "acme/app" {
		t.Fatalf("the project after its host was removed: %+v", pc)
	}
	if !slices.Equal(v.destroyed, []string{"codehosts/forgejo/token"}) {
		t.Fatalf("destroyed %v", v.destroyed)
	}
}

// A module without the webhook verb, or a broker that cannot make one, leaves the project poll-only with the reason; a host without a token is no pick.
func TestNoWebhookIsSaidSo(t *testing.T) {
	s, _, b, svc := newHosts(t)
	s.PutProject("p")
	if err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		_, err := r.CodeHosts().Register(ctx, 1, domain.CodeHost{Name: "bare", Module: "forgejo", WebURL: "https://x.example", APIURL: "https://x.example", HostConfig: fjConfig})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.PickForProject(ctx, 1, "p", "bare", "a/b", "")
	refusedCode(t, err, 409)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "https://codeberg.org", Name: "codeberg", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	b.hookErr = errors.New("this broker has no webhook listener (AO_WEBHOOK_ADDR)")
	got, err := svc.PickForProject(ctx, 1, "p", "codeberg", "a/b", "")
	if err != nil || got.Webhook || !strings.Contains(got.WebhookText, "no webhook listener") {
		t.Fatalf("%v %+v", err, got)
	}
	if h, _ := svc.Get(ctx, "codeberg"); h.WebhookSecret != nil || len(h.Hooked) != 0 { // the broker made no secret: no row names one
		t.Fatalf("a refused webhook declared the secret's row: %+v", h)
	}
	b.modules[0].Verbs = []string{"manifest", "health", "host_check"}
	got, _ = svc.PickForProject(ctx, 1, "p", "codeberg", "a/b", "")
	if got.Webhook || !strings.Contains(got.WebhookText, "makes no webhook") {
		t.Fatalf("%+v", got)
	}
}

// A host registered before its module named a browse_path is refreshed by its next check: the row takes the module's host_config, and FileURL builds the file link.
func TestACheckRefreshesTheHostConfig(t *testing.T) {
	s, _, b, svc := newHosts(t)
	old := fjConfig // the module as it was at registration: no browse_path
	b.modules[0].HostConfig = old
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	h, _ := svc.Get(ctx, "forgejo")
	if h.HostConfig.BrowsePath != "" || h.HostConfig.FileURL(h.WebURL, "a/b", "main", "x.md") != "http://127.0.0.1:3030/a/b" {
		t.Fatalf("before: %+v", h.HostConfig)
	}
	b.modules[0].HostConfig.BrowsePath = "/{repo}/src/branch/{branch}/{path}" // the module, updated since
	if _, err := svc.Check(ctx, "forgejo"); err != nil {
		t.Fatal(err)
	}
	h, _ = svc.Get(ctx, "forgejo")
	if got := h.HostConfig.FileURL(h.WebURL, "a/b", "main", "docs/x.md"); got != "http://127.0.0.1:3030/a/b/src/branch/main/docs/x.md" {
		t.Fatalf("after: %q", got)
	}
	b.modules = nil // not installed: the stored one is kept, and the check says so
	c, err := svc.Check(ctx, "forgejo")
	h, _ = svc.Get(ctx, "forgejo")
	if err != nil || h.HostConfig.BrowsePath == "" || !strings.Contains(c.Text, "as registered") {
		t.Fatalf("%v %q %+v", err, c.Text, h.HostConfig)
	}
	_ = s
}

// A connector that ran and could not reach the address is the host's problem, not Paranoia's own helper's; only a helper that did not run or answered wrongly is internal.
func TestAConnectorErrorIsClassedByWhatFailed(t *testing.T) {
	_, _, b, svc := newHosts(t)
	b.check = domain.HostCheckAnswer{OK: true}
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]domain.Class{
		"the connector's host_check failed (exit status 1): Forgejo at http://10.9.9.9:3000 does not answer: [Errno 111] Connection refused": domain.ClassUnreachable,
		"the connector's answer breaks the contract: host_check: no ok":                                                                      domain.ClassInternal,
		"the connector is not installed as the contract requires: /x does not exist":                                                         domain.ClassInternal,
		"the broker did not answer": domain.ClassInternal,
	} {
		b.callErr = errors.New(raw)
		c, _ := svc.Check(ctx, "forgejo")
		if c.OK || c.Class != want {
			t.Errorf("%q: class %q, want %q", raw, c.Class, want)
		}
	}
}

// The owner's path on a fresh install: the project's code-host step makes the repository on the host through the module's repo_create (the bot creates it, private, with the
// base branch), then picks it as if chosen: connector, config, health and webhook as for a pick, and a history row that names the repository. The verb's input is the name.
func TestCreateARepositoryForAProject(t *testing.T) {
	s, _, b, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("acc1")
	got, err := svc.CreateRepoForProject(ctx, 1, "acc1", "forgejo", "acc1")
	if err != nil || got.Repo != "paranoia-bot/acc1" || !got.Made || !got.HealthOK || !got.Webhook {
		t.Fatalf("%v %+v", err, got)
	}
	if len(b.madeIn) != 1 || b.madeIn[0]["name"] != "acc1" {
		t.Fatalf("the verb's input: %v", b.madeIn)
	}
	if !slices.Equal(b.calls, []string{"forgejo host_check", "forgejo repo_create", "acc1 health", "acc1 webhook"}) {
		t.Fatalf("calls %v", b.calls)
	}
	pc, _ := svc.Project(ctx, "acc1")
	if pc.Host == nil || pc.Repo != "paranoia-bot/acc1" || pc.Config["base"] != "main" || pc.Config["repo"] != "paranoia-bot/acc1" {
		t.Fatalf("picked: %+v", pc)
	}
	hs, _ := s.Read().History().Recent(ctx, 10)
	if len(hs) < 2 || hs[1].Action != "codehost.repo_created" || !strings.Contains(hs[1].Summary, "paranoia-bot/acc1") {
		t.Fatalf("history %+v", hs)
	}
}

// What a create refuses, in words, with nothing saved and the host never asked when the name is no name: a name Forgejo would refuse, a host whose module has no repo_create (say
// so, and what to do), a name that is taken or a token that may not write (the module's words, with what to do).
func TestCreateARepositoryRefusals(t *testing.T) {
	s, _, b, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("acc1")
	before := len(b.calls)
	for _, name := range []string{"", "a/b", "..", ".", "has space", strings.Repeat("x", 101)} {
		_, err := svc.CreateRepoForProject(ctx, 1, "acc1", "forgejo", name)
		refusedCode(t, err, 422)
	}
	if len(b.calls) != before {
		t.Fatalf("the host was asked for a bad name: %v", b.calls[before:])
	}
	b.made = domain.RepoCreateAnswer{OK: false, Detail: "A repository with that name already exists: pick it from the list below, or give another name."}
	_, err := svc.CreateRepoForProject(ctx, 1, "acc1", "forgejo", "taken")
	if refusedCode(t, err, 422); !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "give another name.") || strings.Contains(err.Error(), "Try another") {
		t.Fatalf("taken: %v", err)
	}
	b.made = domain.RepoCreateAnswer{OK: false, Detail: "Forgejo refused to make scope (HTTP 403): required scope(s): [write:user]. Make the bot's token with the scopes write:repository, read:user and write:user"}
	_, err = svc.CreateRepoForProject(ctx, 1, "acc1", "forgejo", "scoped")
	if refusedCode(t, err, 422); !strings.Contains(err.Error(), "write:user") || strings.Contains(err.Error(), "pick it from the list") {
		t.Fatalf("scope: %v", err)
	}
	b.made = domain.RepoCreateAnswer{OK: true, Repo: "paranoia-bot/x", DefaultBranch: "main"}
	mark := len(b.calls)
	_, err = svc.CreateRepoForProject(ctx, 1, "nosuch", "forgejo", "orphan")
	if err == nil || slices.Contains(b.calls[mark:], "forgejo repo_create") {
		t.Fatalf("a bad project reached the host: %v %v", err, b.calls[mark:])
	}
	if pc, _ := svc.Project(ctx, "acc1"); pc.Host != nil || pc.Repo != "" {
		t.Fatalf("a refused create picked: %+v", pc)
	}
	b.modules[0].Verbs = []string{"manifest", "health", "host_check", "repo_list", "webhook"}
	_, err = svc.CreateRepoForProject(ctx, 1, "acc1", "forgejo", "fine")
	if refusedCode(t, err, 409); !strings.Contains(err.Error(), "cannot make repositories") || !strings.Contains(err.Error(), "pick") {
		t.Fatalf("no verb: %v", err)
	}
}

// Saving a repository the bot cannot push to is refused in words, nothing saved (before: "Saved", then a red health); the words offer Create where the module can. A host whose
// module lists no repositories is not asked; a list that fails (or a module that cannot be read) refuses the pick, nothing saved (A2.11).
func TestPickRefusesARepositoryTheBotCannotPushTo(t *testing.T) {
	s, _, b, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("acc1")
	_, err := svc.PickForProject(ctx, 1, "acc1", "forgejo", "paranoia-bot/hello", "main")
	if refusedCode(t, err, 422); !strings.Contains(err.Error(), "paranoia-bot/hello") || !strings.Contains(err.Error(), "Create a repository") || !strings.Contains(err.Error(), "Nothing was saved") {
		t.Fatalf("the words: %v", err)
	}
	if pc, _ := svc.Project(ctx, "acc1"); pc.Host != nil || pc.Repo != "" {
		t.Fatalf("a refused pick was saved: %+v", pc)
	}
	b.modules[0].Verbs = []string{"manifest", "health", "host_check", "repo_list", "webhook"}
	_, err = svc.PickForProject(ctx, 1, "acc1", "forgejo", "paranoia-bot/hello", "main")
	if refusedCode(t, err, 422); strings.Contains(err.Error(), "Create a repository") || !strings.Contains(err.Error(), "write access") {
		t.Fatalf("a module that cannot create offers no Create: %v", err)
	}
	b.modules[0].Verbs = []string{"manifest", "health", "host_check", "webhook"}
	if _, err := svc.PickForProject(ctx, 1, "acc1", "forgejo", "paranoia-bot/hello", "main"); err != nil {
		t.Fatalf("a module with no repo_list is not asked: %v", err)
	}
}

// A2.11: a repo_list that fails does not read as "the bot may push": the pick is refused with a 503 and nothing is saved.
func TestPickRefusesWhenTheRepositoryListCannotBeRead(t *testing.T) {
	s, _, b, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("acc1")
	b.callErr = errors.New("the host did not answer")
	_, err := svc.PickForProject(ctx, 1, "acc1", "forgejo", "paranoia-bot/hello", "main")
	if refusedCode(t, err, 503); !strings.Contains(err.Error(), "Nothing was saved") || !strings.Contains(err.Error(), "paranoia-bot/hello") {
		t.Fatalf("the words: %v", err)
	}
	if pc, _ := svc.Project(ctx, "acc1"); pc.Host != nil || pc.Repo != "" {
		t.Fatalf("a pick whose check could not run was saved: %+v", pc)
	}
}

// One place reads the token's status: Get gives the token the version the vault holds, as List does (the card and the host's own page said "set, version 1" and "no value yet").
func TestGetAndListSayTheSameOfTheToken(t *testing.T) {
	_, _, _, svc := newHosts(t)
	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	l, _ := svc.List(ctx)
	g, err := svc.Get(ctx, "forgejo")
	if err != nil || g.Token == nil || l[0].Token == nil || g.Token.Value != l[0].Token.Value || g.Token.Value.Version != 1 {
		t.Fatalf("get %+v list %+v (%v)", g.Token, l[0].Token, err)
	}
}

// A host's projects move one by one, each through its own pick. One that cannot move stops the Remove, and the words say which projects already moved and that Remove again finishes.
func TestRemovingAHostSaysWhichProjectsAlreadyMoved(t *testing.T) {
	s, _, b, svc := newHosts(t)
	for _, n := range []string{"forgejo", "second"} {
		if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Name: n, Token: "t-" + n}); err != nil {
			t.Fatal(err)
		}
	}
	s.PutProject("p1")
	s.PutProject("p2")
	if _, err := svc.PickForProject(ctx, 1, "p1", "forgejo", "acme/app", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PickForProject(ctx, 1, "p2", "forgejo", "a/b", "main"); err != nil {
		t.Fatal(err)
	}
	b.repos = domain.RepoListAnswer{Repos: []domain.RepoChoice{{Repo: "acme/app", Push: true, DefaultBranch: "main"}}} // the second host cannot reach a/b
	err := svc.RemoveWith(ctx, 1, "forgejo", domain.Replacements{domain.ObjCodeHost: "second"})
	var pd *integrations.PartlyDone
	if !errors.As(err, &pd) || !slices.Equal(pd.Moved, []string{"project (now on second) p1"}) || !strings.Contains(err.Error(), "Press Remove again") {
		t.Fatalf("a pick that fails after one moved: %v", err)
	}
	if pc, _ := svc.Project(ctx, "p1"); pc.Host == nil || pc.Host.Name != "second" {
		t.Fatalf("p1: %+v", pc)
	}
	if _, err := svc.Get(ctx, "forgejo"); err != nil {
		t.Fatalf("the host went although a project is on it: %v", err)
	}
}

// A project on a host moves to the picked host in one Remove: after the pick the project's connector is the new host's, so nothing of the old host is left to hold it and the host goes.
// A connector configured by hand that names the host's token still stops the Remove, in the same words as before.
func TestRemovingAHostWithAProjectOnItFinishesInOneRemove(t *testing.T) {
	s, _, _, svc := newHosts(t)
	for _, n := range []string{"forgejo", "second"} {
		if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Name: n, Token: "t-" + n}); err != nil {
			t.Fatal(err)
		}
	}
	s.PutProject("p1")
	if _, err := svc.PickForProject(ctx, 1, "p1", "forgejo", "acme/app", "main"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveWith(ctx, 1, "forgejo", domain.Replacements{domain.ObjCodeHost: "second"}); err != nil {
		t.Fatalf("one Remove with the pick: %v", err)
	}
	if _, err := svc.Get(ctx, "forgejo"); err == nil {
		t.Fatal("the host is still there")
	}
	if pc, _ := svc.Project(ctx, "p1"); pc.Host == nil || pc.Host.Name != "second" {
		t.Fatalf("p1: %+v", pc)
	}

	if _, err := svc.Register(ctx, 1, integrations.Registration{Module: "forgejo", URL: "http://127.0.0.1:3030", Name: "third", Token: "t-third"}); err != nil {
		t.Fatal(err)
	}
	s.PutProject("hand")
	s.PutConnector("hand", "forgejo", map[string]any{"secrets": map[string]any{"FORGEJO_TOKEN": "codehosts/third/token"}})
	pl, err := svc.Removal(ctx, "third")
	if err != nil {
		t.Fatal(err)
	}
	var hand []string
	for _, h := range pl.Holders {
		if h.Kind == domain.UseConnector && h.Name == "hand" {
			hand = append(hand, h.Why)
		}
	}
	if len(hand) != 1 || !strings.Contains(hand[0], "configured by hand") {
		t.Fatalf("a hand-made connector naming the token: %+v", pl.Holders)
	}
	refusedCode(t, svc.Remove(ctx, 1, "third"), 409)
}
