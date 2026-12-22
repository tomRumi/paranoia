package integrations_test

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// The two code host modules as their manifests describe them (connectors/forgejo, connectors/github): the page names neither, it shows what each says of itself.
var (
	forgejoKind = domain.HostConfig{URLKey: "forgejo_url", RepoKey: "repo", TokenEnv: "FORGEJO_TOKEN", Title: "Forgejo", TokenHelp: "A token of the bot account with the scopes write:repository, read:user and write:user."}
	githubKind  = domain.HostConfig{URLKey: "api_url", RepoKey: "repo", TokenEnv: "GITHUB_TOKEN", WebURLKey: "web_url", Title: "GitHub", DefaultWebURL: "https://github.com",
		DefaultAPIURL: "https://api.github.com", APIPath: "/api/v3", TokenHelp: "A fine-grained token of the bot account, or a classic token with repo."}
)

// hostBroker is the broker as the code hosts service sees it: two installed modules (forgejo, github: no webhook), a host check that names the bot, two repositories, a healthy connector, and a
// webhook it makes unless hookRefusal is set. It records each call.
type hostBroker struct {
	mu          sync.Mutex
	calls       []string
	hookRefusal string
	refuse      bool   // the host check says the token was refused
	noRepos     bool   // the bot may push to no repository yet (a fresh install)
	createWords string // repo_create refuses with these words ("" = it makes the repository)
	made        []string
}

func newHostBroker() *hostBroker { return &hostBroker{} }

func (b *hostBroker) note(c string) {
	b.mu.Lock()
	b.calls = append(b.calls, c)
	b.mu.Unlock()
}

func (b *hostBroker) CodeHostModules(context.Context) ([]domain.CodeHostModule, error) {
	return []domain.CodeHostModule{{Name: "forgejo", HostConfig: forgejoKind, Verbs: []string{"manifest", "health", "host_check", "repo_list", "webhook", "repo_create"}},
		{Name: "github", HostConfig: githubKind, Verbs: []string{"manifest", "health", "host_check", "repo_list"}}}, nil
}

func (b *hostBroker) HostCall(_ context.Context, host, verb string, in map[string]any) ([]byte, error) {
	b.note(host + " " + verb)
	if verb == "repo_create" {
		if b.createWords != "" {
			return json.Marshal(domain.RepoCreateAnswer{OK: false, Detail: b.createWords})
		}
		name, _ := in["name"].(string)
		b.made = append(b.made, name)
		return json.Marshal(domain.RepoCreateAnswer{OK: true, Repo: "paranoia-bot/" + name, Created: true, DefaultBranch: "main", Detail: "made"})
	}
	if verb == "repo_list" && b.noRepos {
		return json.Marshal(domain.RepoListAnswer{Repos: []domain.RepoChoice{}})
	}
	if verb == "repo_list" {
		return json.Marshal(domain.RepoListAnswer{Repos: []domain.RepoChoice{{Repo: "acme/app", Push: true, DefaultBranch: "main"}, {Repo: "owner1/app1", Push: true, DefaultBranch: "main"}}})
	}
	if b.refuse {
		return json.Marshal(domain.HostCheckAnswer{OK: false, Problems: []string{"Forgejo refused the token (401): it is not a token of this instance, or it was deleted"}, Class: "auth"})
	}
	return json.Marshal(domain.HostCheckAnswer{OK: true, APIVersion: "15.0.11", BotLogin: "paranoia-bot", Scopes: []string{"read:user"}, Text: "Forgejo 15.0.11 answers; the token is the bot paranoia-bot."})
}

func (b *hostBroker) ProjectCall(_ context.Context, slug, verb string, _ map[string]any) ([]byte, error) {
	b.note(slug + " " + verb)
	return []byte(`{"ok":true,"problems":[],"points":{"repository":"ok","write access":"ok","base branch":"ok"}}`), nil
}

func (b *hostBroker) Webhook(_ context.Context, slug string) ([]byte, error) {
	b.note(slug + " webhook")
	if b.hookRefusal != "" {
		return json.Marshal(domain.WebhookAnswer{OK: false, Detail: b.hookRefusal})
	}
	return json.Marshal(domain.WebhookAnswer{OK: true, Created: true, ID: 1, Detail: "made the webhook"})
}

func hostCard(page, name string) string {
	i := strings.Index(page, `data-code-host="`+name+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(page[i:], `data-host-projects`)
	return page[i : i+j+200]
}

// code is the project's connector as the service reads it: the connector, its config as JSON and the repository it picked.
func (s *site) code(t *testing.T, slug string) (conn, cfg, repo string) {
	t.Helper()
	pc, err := s.hosts.Project(context.Background(), slug)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(pc.Config, "", " ")
	return pc.Connector, string(b), pc.Repo
}

// The owner registers the Forgejo with its bot token: the form says which token to make, the token goes to the vault only (never the page or a redirect), the card shows the
// bot, the token's version and the scopes in words; the repositories page lists what the bot may push to. A member sees the card without the token's name and registers
// nothing; a post from another site is refused.
func TestTheOwnerRegistersAForgejo(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	page := s.get(t, boss, "/integrations/code-hosts")
	if !strings.Contains(page, `id="host-form"`) || !strings.Contains(page, "write:repository, read:user and write:user") || !strings.Contains(page, `id="hosts-none"`) {
		t.Fatalf("the empty page:\n%s", page)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {hush}}, false); code != 403 {
		t.Fatalf("a post without the site's origin: %d", code)
	}
	if code, _, _ := s.send(t, guest, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {hush}}, true); code != 403 {
		t.Fatalf("a member registers: %d", code)
	}
	code, body, loc := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030/"}, "token": {hush}}, true)
	if code != 303 || loc != "/integrations/code-hosts?done=registered&host=forgejo#host-forgejo" || strings.Contains(body+loc, hush) {
		t.Fatalf("register: %d %s %s", code, loc, body)
	}
	if got := s.v.vals["codehosts/forgejo/token"]; len(got) != 1 || got[0] != hush {
		t.Fatalf("the vault: %v", s.v.vals)
	}
	page = s.get(t, boss, "/integrations/code-hosts")
	c := hostCard(page, "forgejo")
	for _, want := range []string{"paranoia-bot", "set, version 1", "read:user", "http://127.0.0.1:3030", "No webhook:"} {
		if !strings.Contains(c, want) {
			t.Fatalf("the card lacks %q:\n%s", want, c)
		}
	}
	if strings.Contains(page, hush) || strings.Contains(c, "codehosts/forgejo") {
		t.Fatal("the token, or the vault's path of it, is on the page")
	}
	if g := hostCard(s.get(t, guest, "/integrations/code-hosts"), "forgejo"); strings.Contains(g, "version 1") || !strings.Contains(g, "paranoia-bot") {
		t.Fatalf("a member's card:\n%s", g)
	}
	repos := s.get(t, boss, "/integrations/code-hosts/forgejo")
	// the host's own page reads the token's status where the list does (the two said "set, version 1" and "no value yet")
	if one := hostCard(repos, "forgejo"); !strings.Contains(repos, "set, version 1") || strings.Contains(repos, "no value yet") {
		t.Fatalf("the host's own page on the token:\n%s", one+repos)
	}
	if !strings.Contains(repos, `data-repo="acme/app"`) || !strings.Contains(repos, `data-repo="owner1/app1"`) {
		t.Fatalf("the repositories page:\n%s", repos)
	}
	code, body, _ = s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://forgejo.lan:3000"}, "name": {"lan"}, "token": {hush}}, true)
	if code != 422 || !strings.Contains(body, "in the clear") || strings.Contains(body, hush) {
		t.Fatalf("plain http to another machine: %d %s", code, body)
	}
}

// A project picks the host and a repository from the bot's list: the connector is the host's, the config keeps the host keys for a rollback, the health and the webhook
// are said in words. A project whose connector is configured by hand for the same Forgejo gets "Use code host forgejo instead", which keeps its hand-made config. The host
// with a project is not removed (409, in words); configured by hand again, it is.
func TestAProjectPicksTheHostAndARepository(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	if code, _, _ := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {hush}}, true); code != 303 {
		t.Fatal("register")
	}
	pick := s.get(t, boss, "/projects/demo/code-host")
	if !strings.Contains(pick, `<option value="acme/app"`) || !strings.Contains(pick, `id="pick-save"`) {
		t.Fatalf("the pick page:\n%s", pick)
	}
	code, body, _ := s.send(t, boss, "POST", "/projects/demo/code-host", url.Values{"host": {"forgejo"}, "repo": {"acme/app"}, "base": {"main"}}, true)
	if code != 200 || !strings.Contains(body, "The bot can read and push to acme/app") || !strings.Contains(body, "Forgejo calls Paranoia when CI ends") {
		t.Fatalf("pick: %d %s", code, body)
	}
	conn, cfg, repo := s.code(t, "demo")
	if conn != "forgejo" || repo != "acme/app" || !strings.Contains(cfg, `"forgejo_url": "http://127.0.0.1:3030"`) || !strings.Contains(cfg, `"FORGEJO_TOKEN": "codehosts/forgejo/token"`) {
		t.Fatalf("the row: %s %s %s", conn, repo, cfg)
	}

	s.connector(t, "other", "forgejo", `{"forgejo_url":"http://127.0.0.1:3030","repo":"owner1/app1","secrets":{"FORGEJO_TOKEN":"projects/other/forgejo-token/token"}}`)
	s.hb.hookRefusal = "Forgejo lets only an admin of owner1/app1 manage its webhooks"
	code, body, _ = s.send(t, boss, "POST", "/projects/other/code-host/use-host", nil, true)
	if code != 200 || !strings.Contains(body, "poll-only") || !strings.Contains(body, "only an admin") {
		t.Fatalf("use the host instead: %d %s", code, body)
	}
	_, cfg, repo = s.code(t, "other")
	if repo != "owner1/app1" || !strings.Contains(cfg, "projects/other/forgejo-token/token") {
		t.Fatalf("the hand-made config is not kept: %s %s", repo, cfg)
	}
	c := hostCard(s.get(t, boss, "/integrations/code-hosts"), "forgejo")
	if !strings.Contains(c, ">demo<") || !strings.Contains(c, ">other<") || !strings.Contains(c, "calls Paranoia when CI ends, for demo;") {
		t.Fatalf("the card's projects:\n%s", c)
	}
	_, dlg, _ := s.send(t, boss, "GET", "/integrations/remove?kind=code_host&name=forgejo", nil, true) // the project on it moves to another host: a picker, and Remove off until one is picked
	if !strings.Contains(dlg, `href="/projects/demo/settings">project demo</a>`) || !strings.Contains(dlg, `name="replace_code_host"`) || !strings.Contains(dlg, "disabled data-blocked") {
		t.Fatalf("the dialog of a host with projects: %s", dlg)
	}
	for _, p := range []string{"demo", "other"} {
		if code, _, loc := s.send(t, boss, "POST", "/projects/"+p+"/code-host/by-hand", nil, true); code != 303 || loc != "/projects/"+p+"/settings#connector-section" {
			t.Fatalf("by hand %s: %d %s", p, code, loc)
		}
	}
	code, body, _ = s.send(t, boss, "POST", "/integrations/code-hosts/remove", url.Values{"name": {"forgejo"}}, true)
	if code != 409 || !strings.Contains(body, "connector demo holds it") { // demo's kept config names the host's token; other's names its own
		t.Fatalf("remove while a hand-made config names the token: %d %s", code, body)
	}
	s.connector(t, "demo", "", `{}`)
	if code, _, loc := s.send(t, boss, "POST", "/integrations/code-hosts/remove", url.Values{"name": {"forgejo"}}, true); code != 303 || loc != "/integrations/code-hosts?done=removed" {
		t.Fatalf("remove: %d %s", code, loc)
	}
	if len(s.v.destroyed) != 1 || s.v.destroyed[0] != "codehosts/forgejo/token" {
		t.Fatalf("destroyed %v", s.v.destroyed)
	}
}

// GitHub is a kind like Forgejo, described by its module: the form says which token to make and that an empty address is github.com; registered so, the host's API address
// is the module's (api.github.com) and the card shows both; a project's pick says it is poll-only, since the module makes no webhook. An Enterprise server's API follows
// from its address by the module's api_path.
func TestGitHubIsRegisteredFromWhatItsModuleSays(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	page := s.get(t, boss, "/integrations/code-hosts")
	if !strings.Contains(page, "<b>GitHub:</b> an empty address is https://github.com (its API, https://api.github.com, follows from it).") || !strings.Contains(page, "classic token with repo") {
		t.Fatalf("the form's GitHub help:\n%s", page)
	}
	code, body, loc := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"github"}, "url": {""}, "token": {hush}}, true)
	if code != 303 || loc != "/integrations/code-hosts?done=registered&host=github#host-github" || strings.Contains(body+loc, hush) {
		t.Fatalf("register: %d %s %s", code, loc, body)
	}
	h, err := s.hosts.Get(context.Background(), "github")
	if err != nil || h.WebURL != "https://github.com" || h.APIURL != "https://api.github.com" || h.HostConfig != githubKind {
		t.Fatalf("the host: %+v %v", h, err)
	}
	c := hostCard(s.get(t, boss, "/integrations/code-hosts"), "github")
	for _, want := range []string{">GitHub<", `href="https://github.com"`, "data-host-api>https://api.github.com<", "paranoia-bot"} {
		if !strings.Contains(c, want) {
			t.Fatalf("the card lacks %q:\n%s", want, c)
		}
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"github"}, "name": {"github-corp"}, "url": {"https://git.corp.example"}, "token": {hush}}, true); code != 303 {
		t.Fatalf("an Enterprise server: %d", code)
	}
	if h, _ := s.hosts.Get(context.Background(), "github-corp"); h.APIURL != "https://git.corp.example/api/v3" || h.WebURL != "https://git.corp.example" {
		t.Fatalf("an Enterprise server's addresses: %s %s", h.WebURL, h.APIURL)
	}
	code, body, _ = s.send(t, boss, "POST", "/projects/demo/code-host", url.Values{"host": {"github"}, "repo": {"acme/app"}}, true)
	if code != 200 || !strings.Contains(body, "The module github makes no webhook") || strings.Contains(strings.Join(s.hb.calls, " "), "demo webhook") {
		t.Fatalf("the pick on GitHub: %d %s (calls %v)", code, body, s.hb.calls)
	}
	if conn, cfg, repo := s.code(t, "demo"); conn != "github" || repo != "acme/app" || !strings.Contains(cfg, `"api_url": "https://api.github.com"`) || !strings.Contains(cfg, `"web_url": "https://github.com"`) {
		t.Fatalf("the project's connector: %s %s %s", conn, repo, cfg)
	}
}

// The fresh owner's way to a repository (nothing but the GUI): the project's code-host page offers "Create a repository" with the name prefilled from the project's slug; the
// bot makes it on the host and it is picked as if chosen (connector, repository, health, webhook, and the page says it was made). Where the host refuses (name taken) the page
// says what happened and what to do, and nothing is saved. A member sees no form. The host's own page no longer promises a button that was not there.
func TestAProjectCreatesItsRepositoryFromTheGUI(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	if code, _, _ := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {hush}}, true); code != 303 {
		t.Fatal("register")
	}
	pick := s.get(t, boss, "/projects/demo/code-host")
	if !strings.Contains(pick, `id="create-form"`) || !strings.Contains(pick, `id="create-name"`) || !strings.Contains(pick, `value="demo"`) || !strings.Contains(pick, `id="create-save"`) || !strings.Contains(pick, "Create a repository") {
		t.Fatalf("the pick page has no Create:\n%s", pick)
	}
	if g := s.get(t, guest, "/projects/demo/code-host"); strings.Contains(g, `id="create-form"`) {
		t.Fatalf("a member sees the Create form:\n%s", g)
	}
	if h := s.get(t, boss, "/integrations/code-hosts/forgejo"); strings.Contains(h, "or let it make one") || !strings.Contains(h, "Create a repository") {
		t.Fatalf("the host's page:\n%s", h)
	}
	s.hb.createWords = "A repository with that name already exists: pick it from the list below, or give another name."
	code, body, _ := s.send(t, boss, "POST", "/projects/demo/code-host/create", url.Values{"host": {"forgejo"}, "name": {"demo"}}, true)
	if code != 422 || !strings.Contains(body, `id="pick-refusal"`) || !strings.Contains(body, "already exists") || !strings.Contains(body, "give another name") || strings.Contains(body, "Try another") {
		t.Fatalf("a refused create: %d %s", code, body)
	}
	if conn, _, repo := s.code(t, "demo"); repo != "" || conn == "forgejo" {
		t.Fatalf("a refused create saved: %s %s", conn, repo)
	}
	s.hb.createWords = ""
	if code, _, _ := s.send(t, guest, "POST", "/projects/demo/code-host/create", url.Values{"host": {"forgejo"}, "name": {"demo"}}, true); code != 403 {
		t.Fatalf("a member creates: %d", code)
	}
	code, body, _ = s.send(t, boss, "POST", "/projects/demo/code-host/create", url.Values{"host": {"forgejo"}, "name": {"demo"}}, true)
	if code != 200 || !strings.Contains(body, `id="picked-created"`) || !strings.Contains(body, "paranoia-bot/demo") || !strings.Contains(body, "The bot can read and push to paranoia-bot/demo") || !strings.Contains(body, "Forgejo calls Paranoia when CI ends") {
		t.Fatalf("create: %d %s", code, body)
	}
	conn, cfg, repo := s.code(t, "demo")
	if conn != "forgejo" || repo != "paranoia-bot/demo" || !strings.Contains(cfg, `"base": "main"`) || len(s.hb.made) != 1 || s.hb.made[0] != "demo" {
		t.Fatalf("the row: %s %s %s %v", conn, repo, cfg, s.hb.made)
	}
}

// Saving a repository the bot cannot push to is refused in plain words and offers Create: no "Saved" with a red health below. Nothing is saved.
func TestSavingAnUnreadableRepositoryIsRefused(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	if code, _, _ := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {hush}}, true); code != 303 {
		t.Fatal("register")
	}
	code, body, _ := s.send(t, boss, "POST", "/projects/demo/code-host", url.Values{"host": {"forgejo"}, "repo_typed": {"paranoia-bot/hello"}, "base": {"main"}}, true)
	if code != 422 || strings.Contains(body, "Saved") || !strings.Contains(body, `id="pick-refusal"`) || !strings.Contains(body, "paranoia-bot/hello") || !strings.Contains(body, "Create a repository") || !strings.Contains(body, `id="create-form"`) {
		t.Fatalf("an unreadable repository: %d %s", code, body)
	}
	if conn, _, repo := s.code(t, "demo"); repo != "" || conn == "forgejo" {
		t.Fatalf("saved: %s %s", conn, repo)
	}
}

// A fresh install: the bot may push to no repository. The project's code-host page still opens on one clear action, Create a repository (name prefilled), with the pick of an
// existing repository below it; the host's own page explains the empty list and says where Create is.
func TestAFreshInstallOffersCreateFirst(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.hb.noRepos = true
	if code, _, _ := s.send(t, boss, "POST", "/integrations/code-hosts", url.Values{"module": {"forgejo"}, "url": {"http://127.0.0.1:3030"}, "token": {hush}}, true); code != 303 {
		t.Fatal("register")
	}
	pick := s.get(t, boss, "/projects/demo/code-host")
	i, j := strings.Index(pick, `id="create-form"`), strings.Index(pick, `id="pick-form"`)
	if i < 0 || j < 0 || i > j || !strings.Contains(pick, `id="pick-repo-typed"`) || strings.Contains(pick, `id="pick-repo"`) {
		t.Fatalf("Create does not come first on an empty host (create %d, pick %d):\n%s", i, j, pick)
	}
	if h := s.get(t, boss, "/integrations/code-hosts/forgejo"); !strings.Contains(h, "None: the bot may push to no repository yet") || !strings.Contains(h, "or make one (see below)") || !strings.Contains(h, `id="host-create-hint"`) {
		t.Fatalf("the host's page on a fresh install:\n%s", h)
	}
}
