package setup_test

import (
	"context"
	"errors"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/domain/integrations"
)

// flakyCatalog is the broker's list of installed connectors, which a test can make fail or shrink between two page loads.
type flakyCatalog struct {
	list []connector.Offered
	err  error
	asks int
}

func (c *flakyCatalog) Installed(context.Context) ([]connector.Offered, error) {
	c.asks++
	return c.list, c.err
}

var (
	reForm   = regexp.MustCompile(`(?s)<form[^>]*id="settings-form".*?</form>`)
	reInput  = regexp.MustCompile(`<input\b([^>]*)>`)
	reSelect = regexp.MustCompile(`(?s)<select\b([^>]*)>(.*?)</select>`)
	reArea   = regexp.MustCompile(`(?s)<textarea\b([^>]*)>(.*?)</textarea>`)
	reOption = regexp.MustCompile(`<option\b([^>]*)>`)
	reAttr   = regexp.MustCompile(`\b([a-z_-]+)(?:="([^"]*)")?`)
)

func attrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range reAttr.FindAllStringSubmatch(s, -1) {
		m[a[1]] = html.UnescapeString(a[2])
		if _, ok := m[a[1]+"!"]; !ok {
			m[a[1]+"!"] = "1"
		}
	}
	return m
}

// renderedForm is what a browser would post from the settings page as rendered: every named field that is not disabled, with the value or the selected option shown.
func renderedForm(t *testing.T, page string) url.Values {
	t.Helper()
	form := reForm.FindString(page)
	if form == "" {
		t.Fatalf("no settings form in the page:\n%s", page)
	}
	v := url.Values{}
	for _, m := range reInput.FindAllStringSubmatch(form, -1) {
		a := attrs(m[1])
		switch {
		case a["name"] == "" || a["disabled!"] != "":
		case a["type"] == "checkbox":
			if a["checked!"] != "" {
				v.Set(a["name"], "on")
			}
		default:
			v.Set(a["name"], a["value"])
		}
	}
	for _, m := range reSelect.FindAllStringSubmatch(form, -1) {
		a := attrs(m[1])
		if a["name"] == "" || a["disabled!"] != "" {
			continue
		}
		first, set := "", false
		for i, o := range reOption.FindAllStringSubmatch(m[2], -1) {
			oa := attrs(o[1])
			if i == 0 {
				first = oa["value"]
			}
			if oa["selected!"] != "" {
				v.Set(a["name"], oa["value"])
				set = true
			}
		}
		if !set {
			v.Set(a["name"], first)
		}
	}
	for _, m := range reArea.FindAllStringSubmatch(form, -1) {
		if a := attrs(m[1]); a["name"] != "" && a["readonly!"] == "" {
			v.Set(a["name"], html.UnescapeString(m[2]))
		}
	}
	return v
}

func (s *site) conn() (c, cfg string) {
	s.pool.QueryRow(context.Background(), `SELECT coalesce(connector,''), connector_config::text FROM ao.projects WHERE slug='demo'`).Scan(&c, &cfg)
	return
}

// What the page renders is what a save posts, and a save of it never takes the connector away: not when the owner switches connector (the page still holds the old one's fields), not
// when the broker cannot list the installed connectors, not when the project's connector is no longer in the list. A save that changes nothing about the connector does not ask the broker.
func TestASaveOfTheRenderedPageKeepsTheConnector(t *testing.T) {
	cat := &flakyCatalog{list: []connector.Offered{wpLike, {Name: "other", Manifest: connector.Manifest{Verbs: []string{"manifest"}}}}}
	testCatalog = cat
	t.Cleanup(func() { testCatalog = nil })
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `UPDATE ao.projects SET connector='wp-like', connector_config='{"site_url":"https://x.example.test/"}', active=false WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/projects/demo/settings")
	form := renderedForm(t, page)
	if form.Get("connector") != "wp-like" || form.Get("connector_set") != "1" || form.Get("cfg_site_url") != "https://x.example.test/" {
		t.Fatalf("the page renders the connector it has, with its fields: %v", form)
	}

	// 1. an unchanged pick is no pick: the page is saved as rendered, the broker is not asked, nothing changes
	asks := cat.asks
	if code, b := s.post(boss, "/projects/demo/settings", form); code != 303 {
		t.Fatalf("save of the rendered page: %d %s", code, b)
	}
	if c, cfg := s.conn(); c != "wp-like" || !strings.Contains(cfg, "x.example.test") || cat.asks != asks {
		t.Fatalf("an unchanged connector section: %q %s, broker asked %d times", c, cfg, cat.asks-asks)
	}

	// 2. switching connector: the fields posted are the old connector's; they are not read, the new one starts with an empty config
	sw := renderedForm(t, page)
	sw.Set("connector", "other")
	if code, b := s.post(boss, "/projects/demo/settings", sw); code != 303 {
		t.Fatalf("switch with the old connector's fields posted: %d %s", code, b)
	}
	if c, cfg := s.conn(); c != "other" || cfg != "{}" {
		t.Fatalf("switched, config empty: %q %s", c, cfg)
	}

	// 3. the broker cannot list the connectors: the page sends no connector_set, and saving it changes the goals and leaves the connector
	cat.err = errors.New("the socket is gone")
	s.pool.Exec(ctx, `UPDATE ao.projects SET active=true WHERE slug='demo'`)
	_, page = s.get(boss, "/projects/demo/settings")
	if strings.Contains(page, `name="connector_set"`) || !strings.Contains(page, `<option value="other" selected>`) || !strings.Contains(page, "did not list the installed connectors") {
		t.Fatalf("an unreadable catalog: no connector_set, the current connector shown, the reason said:\n%s", page)
	}
	form = renderedForm(t, page)
	form.Set("goals", "New goals while the broker is down.")
	if code, b := s.post(boss, "/projects/demo/settings", form); code != 303 {
		t.Fatalf("a running project's save does not depend on the broker: %d %s", code, b)
	}
	var goals string
	s.pool.QueryRow(ctx, `SELECT goals FROM ao.projects WHERE slug='demo'`).Scan(&goals)
	if c, _ := s.conn(); c != "other" || goals != "New goals while the broker is down." {
		t.Fatalf("catalog down: connector %q, goals %q", c, goals)
	}

	// 4. the project's connector is not in the list: it is still the selected option, and saving the page keeps it (and its stored config)
	s.pool.Exec(ctx, `UPDATE ao.projects SET connector='wp-like', connector_config='{"site_url":"https://x.example.test/"}' WHERE slug='demo'`)
	cat.err, cat.list = nil, []connector.Offered{{Name: "other", Manifest: connector.Manifest{Verbs: []string{"manifest"}}}}
	_, page = s.get(boss, "/projects/demo/settings")
	if !strings.Contains(page, `<option value="wp-like" selected>`) || strings.Contains(page, `name="cfg_site_url"`) {
		t.Fatalf("a connector that is not listed is shown as the current one, without fields:\n%s", page)
	}
	form = renderedForm(t, page)
	if code, b := s.post(boss, "/projects/demo/settings", form); code != 303 {
		t.Fatalf("save with the current connector absent from the catalog: %d %s", code, b)
	}
	if c, cfg := s.conn(); c != "wp-like" || !strings.Contains(cfg, "x.example.test") {
		t.Fatalf("absent from the catalog, kept: %q %s", c, cfg)
	}
}

// A project names only secrets of its own (under projects/<slug>/ in the vault list; connector_only ones included), and says why when not.
func TestASecretLineNamesOnlyThisProjectsSecrets(t *testing.T) {
	testCatalog = &flakyCatalog{list: []connector.Offered{wpLike}}
	t.Cleanup(func() { testCatalog = nil })
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `UPDATE ao.projects SET connector='wp-like', connector_config='{}', active=false WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('demo-ssh','projects/demo/ssh','private_key', true), ('other-mcp','projects/other/site-mcp','password', false), ('shared-key','shared/key','v', false)`); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/projects/demo/settings")
	save := func(line string) (int, string) {
		f := renderedForm(t, page)
		f.Set("cfg_secrets", line)
		return s.post(boss, "/projects/demo/settings", f)
	}
	for _, bad := range []string{"A=other-mcp", "A=shared-key", "A=no-such-secret"} {
		if code, b := save(bad); code != 422 || !strings.Contains(b, "secret") {
			t.Errorf("%s: %d %s", bad, code, b)
		}
	}
	if _, cfg := s.conn(); strings.Contains(cfg, "secrets") {
		t.Fatalf("a refused save stored %s", cfg)
	}
	if code, b := save("SITE_KEY=demo-ssh"); code != 303 {
		t.Fatalf("its own connector_only secret: %d %s", code, b)
	}
}

// A model provider module (profile provider, design M3 §4.1) serves no project: the project's connector list leaves it out, and a crafted pick of it is refused in words.
func TestAProviderModuleIsNotAProjectsConnector(t *testing.T) {
	prov := connector.Offered{Name: "claude", Manifest: connector.Manifest{Profile: "provider", Verbs: []string{"manifest", "check"}}, Provider: &integrations.ProviderManifest{Profile: "provider", Title: "Claude"}}
	testCatalog = &flakyCatalog{list: []connector.Offered{wpLike, prov}}
	t.Cleanup(func() { testCatalog = nil })
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/projects/demo/settings")
	if !strings.Contains(page, `<option value="wp-like"`) || strings.Contains(page, `<option value="claude"`) {
		t.Fatalf("the connector list offers a provider module:\n%s", page)
	}
	form := renderedForm(t, page)
	form.Set("connector", "claude")
	if code, b := s.post(boss, "/projects/demo/settings", form); code != 422 || !strings.Contains(b, "model provider module") {
		t.Fatalf("a crafted pick of a provider module: %d %s", code, b)
	}
	if c, _ := s.conn(); c == "claude" {
		t.Fatal("a provider module became the project's connector")
	}
}

// The project's Settings show its code host (design M3 §5.4). A connector configured by hand for a registered Forgejo's address gets "Use code host forgejo instead" (the
// production project paranoia's case after 0730); a project on the host shows the host, its repository and the webhook in words, and the typed connector box is not sent, so a
// save of the rendered page leaves the host's connector exactly as it is.
func TestTheSettingsPageShowsTheCodeHost(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO ao.code_hosts(name, module, web_url, api_url, bundled, host_config) VALUES ('forgejo','forgejo','http://127.0.0.1:3030','http://127.0.0.1:3030',true,'{"url_key":"forgejo_url","repo_key":"repo","token_env":"FORGEJO_TOKEN"}')`,
		`UPDATE ao.projects SET connector='forgejo', connector_config='{"forgejo_url":"http://127.0.0.1:3030","repo":"owner1/app1","secrets":{"FORGEJO_TOKEN":"projects/demo/forgejo-token/token"}}' WHERE slug='demo'`,
	} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, page := s.get(boss, "/projects/demo/settings")
	if !strings.Contains(page, `id="code-host-legacy"`) || !strings.Contains(page, "Use code host forgejo instead") || !strings.Contains(page, "projects/demo/forgejo-token/token") ||
		!strings.Contains(page, `action="/projects/demo/code-host/use-host"`) || !strings.Contains(page, `id="connector-section"`) || strings.Contains(page, `id="connector-on-host"`) {
		t.Fatalf("a connector configured by hand for the registered Forgejo:\n%s", page)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ao.projects SET code_host_id=(SELECT id FROM ao.code_hosts WHERE name='forgejo'), repo='owner1/app1', webhook_ok=false,
		webhook_text='No webhook: Forgejo lets only an admin manage its webhooks. CI results are noticed on the engine''s next look.' WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	_, page = s.get(boss, "/projects/demo/settings")
	if !strings.Contains(page, `id="code-host-current"`) || !strings.Contains(page, `<span class="mono" id="code-host-repo">owner1/app1</span>`) || !strings.Contains(page, "poll-only") ||
		!strings.Contains(page, "only an admin") || strings.Contains(page, `name="connector_set"`) || !strings.Contains(page, `id="connector-on-host"`) {
		t.Fatalf("a project on the host:\n%s", page)
	}
	before, _ := s.conn()
	form := renderedForm(t, page)
	if code, b := s.post(boss, "/projects/demo/settings", form); code != 303 {
		t.Fatalf("save: %d %s", code, b)
	}
	var host *int64
	s.pool.QueryRow(ctx, `SELECT code_host_id FROM ao.projects WHERE slug='demo'`).Scan(&host)
	if c, cfg := s.conn(); c != before || host == nil || !strings.Contains(cfg, "projects/demo/forgejo-token/token") {
		t.Fatalf("a save of the page changed the host's connector: %q %s %v", c, cfg, host)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ao.projects SET connector=NULL, connector_config='{}', code_host_id=NULL, repo=NULL WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if _, page = s.get(boss, "/projects/demo/settings"); !strings.Contains(page, `id="code-host-pick"`) {
		t.Fatalf("a project with no connector is offered the registered host:\n%s", page)
	}
}
