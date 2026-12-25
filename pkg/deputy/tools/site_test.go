package tools

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/richtext"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

var markdownLink, barePath = regexp.MustCompile(`\[[^\]]*\]\([^)]*\)`), regexp.MustCompile(`/(projects|integrations|settings)/[a-z]*`)

// site_status says whether a host is connected, not connected, connected to another project, on the never list or failing its check, with the page to open and no secret (PAR-110 A6).
func TestSiteStatusSaysHowAHostIsConnected(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy) VALUES ('shop','http','https://shop.example.com/tools/mcp?key=in-the-address','gateway_allowlist')`,
		`INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy, last_check_at, last_check_ok, last_check_text) VALUES ('broken','http','https://broken.example.com/mcp','gateway_allowlist', now(), false, 'the server did not answer')`,
		`UPDATE ao.env_versions SET mcp_server_ids=ARRAY(SELECT id FROM ao.mcp_servers WHERE name IN ('shop','broken'))
			WHERE id IN (SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug='demo')`,
		`UPDATE ao.settings SET value='["live.example.net"]' WHERE key='egress_never_hosts'`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var run int64
	if run, _, err = dbtest.InsertRun(ctx, pool, "site-run", "ro", "", 901); err != nil {
		t.Fatal(err)
	}
	s := New(Deps{DB: pool}, "tok")
	about := deputy.Caller{RunID: run, Kind: "chat"}
	none := deputy.Caller{Kind: "chat"}
	for _, c := range []struct {
		by    deputy.Caller
		host  string
		wants []string
	}{
		{about, "https://SHOP.example.com/some/page", []string{"connected to this session's project demo", "request_access", "[targets of demo](/projects/demo/targets)", "[shop](/integrations/tools/shop)"}},
		{none, "shop.example.com", []string{"a new session about that project", "[targets of demo](/projects/demo/targets)"}},
		{about, "broken.example.com", []string{"Failing check", "the server did not answer"}},
		{about, "other.example.org", []string{"is not connected", "[targets of demo](/projects/demo/targets)", "[Credentials](/integrations/credentials)"}},
		{about, "live.example.net", []string{"never list", "[Limits](/settings/limits)", "cannot be requested"}},
	} {
		out, err := s.siteStatus(ctx, c.by, []byte(`{"host":"`+c.host+`"}`))
		if err != nil {
			t.Fatalf("%s: %v", c.host, err)
		}
		for _, w := range c.wants {
			if !strings.Contains(out, w) {
				t.Errorf("%s: %q is not in %q", c.host, w, out)
			}
		}
		// The chat draws an answer with richtext: every page named must come out as a link the owner can click.
		drawn := string(richtext.HTML(out))
		for _, w := range c.wants {
			if _, path, isLink := strings.Cut(w, "]("); isLink {
				if a := `<a href="` + strings.TrimSuffix(path, ")") + `"`; !strings.Contains(drawn, a) {
					t.Errorf("%s: %q is not in the drawn answer %q", c.host, a, drawn)
				}
			}
		}
		if bare := barePath.FindString(markdownLink.ReplaceAllString(out, "")); bare != "" {
			t.Errorf("%s: a page is named without a link: %q in %q", c.host, bare, out)
		}
		if strings.Contains(out, "in-the-address") {
			t.Errorf("%s: the answer carries part of an address: %q", c.host, out)
		}
	}
}
