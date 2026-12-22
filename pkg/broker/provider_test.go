package broker

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/domain/integrations"
)

// installModules copies connectors (name -> source file) into a root-owned-by-the-test-user connectors directory, as ops/install-connectors.sh does.
func installModules(t *testing.T, mods map[string]string) *connector.Runner {
	t.Helper()
	root := t.TempDir()
	os.Chmod(root, 0o755)
	for name, src := range mods {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(root, name), 0o755)
		os.WriteFile(filepath.Join(root, name, "connector"), b, 0o755)
	}
	return &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
}

var builtinModules = map[string]string{"claude": "../../connectors/claude/connector", "openrouter": "../../connectors/openrouter/connector",
	"fake-provider": "../../seed/connectors/fake-provider/connector", "fake": "../../seed/connectors/fake/connector"}

// GET /connectors lists the provider modules with their whole manifest; the site connector has none.
func TestConnectorsListsTheProviderModules(t *testing.T) {
	a := &Admin{Connectors: installModules(t, builtinModules)}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/connectors", nil))
	var got []connector.Offered
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got) != 4 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, o := range got {
		if o.Err != "" {
			t.Errorf("%s: %s", o.Name, o.Err)
		}
		if (o.Provider != nil) == (o.Name == "fake") || o.ForProjects() != (o.Name == "fake") {
			t.Errorf("%s: provider manifest %v, for projects %v", o.Name, o.Provider, o.ForProjects())
		}
	}
}

// POST /provider/<name>/<verb>: the provider's module runs with the provider's key as PROVIDER_SECRET only, its answer has no key in it, and the hand-out is recorded.
func TestTheBrokerRunsTheProvidersModuleWithItsKey(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	const token = "sk-an" + "t-oat01-PROVIDER-TOKEN-0123456789abcdef"
	w.bao.set("agent_orchestrator", "providers/claude-max", map[string]any{"oauth_token": token})
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind,label) VALUES ('providers/claude-max/oauth_token','agent_orchestrator/providers/claude-max','oauth_token','provider_key','claude-max')`)
	x(`INSERT INTO ao.providers(name,module,wire,base_url,auth,secret_ref_id) SELECT 'claude-max','claude','anthropic','https://api.anthropic.com','anthropic_oauth',id FROM ao.secret_refs WHERE name='providers/claude-max/oauth_token'`)
	x(`INSERT INTO ao.providers(name,module,wire,base_url,auth) VALUES ('fake-provider','fake-provider','openai',$1,'none'), ('a-site','fake','openai','https://x.example/v1','none')`, integrations.TestBaseURL)
	c, a := w.admin(t, false)
	a.Connectors = installModules(t, builtinModules)

	code, out := post(c, "/provider/claude-max/check", "")
	if code != 200 || !strings.Contains(out, `"ok": true`) || !strings.Contains(out, "form") || strings.Contains(out, token) {
		t.Fatalf("the Max token's check: %d %s", code, out)
	}
	if h := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE 'provider key providers/claude-max/oauth_token handed to provider module claude for its check%')`); h != "1" {
		t.Errorf("the hand-out is not on record: %s", h)
	}
	if strings.Contains(w.q(`(SELECT string_agg(summary,' ') FROM ao.history)`), token) {
		t.Error("the key is in the journal")
	}
	if used := w.q(`(SELECT last_used_by FROM ao.secret_refs WHERE name='providers/claude-max/oauth_token')`); !strings.Contains(used, "provider module claude") {
		t.Errorf("last use: %s", used)
	}
	if code, out := post(c, "/provider/claude-max/models", "{}"); code != 200 || !strings.Contains(out, "claude-opus-5-5") || !strings.Contains(out, "Known models") {
		t.Errorf("models: %d %s", code, out)
	}
	if code, out := post(c, "/provider/claude-max/model_info", `{"model":"claude-opus-5-5"}`); code != 200 || !strings.Contains(out, "1000000") {
		t.Errorf("model_info from the known models: %d %s", code, out)
	}
	// the Max token rule: the subscription token leaves the vault for its form check only; the known models are asked with no key
	if h := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE 'provider key providers/claude-max/oauth_token%')`); h != "1" {
		t.Errorf("the subscription token was handed out %s times, want once (its check)", h)
	}
	if code, out := post(c, "/provider/fake-provider/check", ""); code != 200 || !strings.Contains(out, `"ok": true`) {
		t.Errorf("a provider with no key: %d %s", code, out)
	}
	for _, c2 := range []struct {
		path string
		code int
		says string
	}{
		{"/provider/fakeprov/check", 409, "added by hand"}, // the world's provider has no module
		{"/provider/a-site/check", 409, "not a provider module"},
		{"/provider/nosuch/check", 404, "no model provider"},
		{"/provider/claude-max/publish", 400, "not an admin verb"},
		{"/provider/claude-max/manifest", 400, "not an admin verb"},
		{"/provider/claude-max/model_info", 400, "needs"},
	} {
		if code, out := post(c, c2.path, "{}"); code != c2.code || !strings.Contains(out, c2.says) {
			t.Errorf("%s: %d %s, want %d saying %q", c2.path, code, out, c2.code, c2.says)
		}
	}
	// through the client and the service's adapter: the modules of profile provider only, and a refusal in the broker's words
	sock := filepath.Join(t.TempDir(), "admin2.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go a.Serve(ctx, sock)
	pb := ProviderBroker{C: AdminClient{Sock: sock}}
	var mods []integrations.ProviderModule
	var err error
	for i := 0; i < 50; i++ {
		if mods, err = pb.ProviderModules(ctx); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil || len(mods) != 3 || mods[0].Name != "claude" || mods[0].Manifest.Title != "Claude (Anthropic)" {
		t.Fatalf("ProviderModules: %v %+v", err, mods)
	}
	if out, err := pb.ProviderCall(ctx, "fake-provider", "model_info", map[string]any{"model": "fake-model"}); err != nil || !strings.Contains(string(out), "200000") {
		t.Errorf("ProviderCall: %v %s", err, out)
	}
	if _, err := pb.ProviderCall(ctx, "a-site", "check", nil); err == nil || !strings.Contains(err.Error(), "not a provider module") {
		t.Errorf("a refusal through the adapter: %v", err)
	}
}
