package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/domain/integrations"
	service "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
)

const (
	hostToken    = "HOST-BOT-TOKEN-0123456789abcdef"
	projectToken = "PROJECT-TOKEN-0123456789abcdef"
)

// miniForgejo is the few Forgejo endpoints the connector's health, git manifest, host_check and webhook read: it records each call with the token it came with, and answers
// only for the repository acme/app and the host token, or the project token. Each answer is the shape Forgejo 15 gives (pkg/connector/testdata/forgejo).
type miniForgejo struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []string // "METHOD path token"
	hooks []map[string]any
	made  []map[string]any // the bodies POST /user/repos took
	// noIssues is a token that may not read comments (no read:issue); newToken is one more the host accepts, as the bot's.
	noIssues, newToken string
}

func newMiniForgejo(t *testing.T) *miniForgejo {
	f := &miniForgejo{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "token ")
		who := map[string]string{hostToken: "host", projectToken: "project"}[tok]
		if f.newToken != "" && tok == f.newToken {
			who = "host"
		}
		f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+who)
		say := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if who == "" {
			say(401, map[string]any{"message": "token does not exist"})
			return
		}
		switch p := strings.TrimPrefix(r.URL.Path, "/api/v1"); {
		case p == "/repos/search":
			say(200, map[string]any{"data": []any{map[string]any{"full_name": "acme/app"}}})
		case p == "/repos/acme/app/issues/comments" && tok == f.noIssues:
			say(403, map[string]any{"message": "token does not have at least one of required scope(s): [read:issue]"})
		case p == "/repos/acme/app/issues/comments":
			say(200, []any{})
		case p == "/version":
			say(200, map[string]any{"version": "15.0.11"})
		case p == "/user":
			say(200, map[string]any{"login": "paranoia-bot"})
		case p == "/user/repos" && r.Method == "POST":
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			f.made = append(f.made, in)
			say(201, map[string]any{"full_name": "paranoia-bot/" + in["name"].(string), "default_branch": "main"})
		case p == "/repos/acme/app":
			say(200, map[string]any{"full_name": "acme/app", "permissions": map[string]any{"push": true, "admin": true}})
		case p == "/repos/acme/app/branches/main":
			say(200, map[string]any{"name": "main", "commit": map[string]any{"id": "m0"}})
		case p == "/repos/acme/app/hooks" && r.Method == "GET":
			say(200, f.hooks)
		case p == "/repos/acme/app/hooks" && r.Method == "POST":
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			in["id"] = len(f.hooks) + 1
			f.hooks = append(f.hooks, in)
			say(201, map[string]any{"id": in["id"]})
		case strings.HasPrefix(p, "/repos/acme/app/hooks/") && r.Method == "PATCH":
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			f.hooks[0]["config"] = in["config"]
			say(200, f.hooks[0])
		default:
			say(404, map[string]any{"message": "not found"})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *miniForgejo) saw() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func (f *miniForgejo) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// codeHostWorld installs connectors/forgejo, registers the code host forgejo at the mini Forgejo with its bot token (shared, connector only, in the vault), and gives the
// project demo its own token as well (projects/demo/forgejo-token), so a test can tell which one a call came with.
func codeHostWorld(t *testing.T) (*world, *miniForgejo, *Admin, func(path, body string) (int, string)) {
	t.Helper()
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	root := t.TempDir()
	os.Chmod(root, 0o755)
	os.MkdirAll(filepath.Join(root, "forgejo"), 0o755)
	src, err := os.ReadFile("../../connectors/forgejo/connector")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "forgejo", "connector"), src, 0o755)
	fj := newMiniForgejo(t)
	w.bao.set("agent_orchestrator", "codehosts/forgejo", map[string]any{"token": hostToken})
	w.bao.set("projects", "demo/forgejo-token", map[string]any{"token": projectToken})
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('codehosts/forgejo/token','agent_orchestrator/codehosts/forgejo','token',true),
			('projects/demo/forgejo-token/token','projects/demo/forgejo-token','token',true)`,
		`INSERT INTO ao.code_hosts(name, module, web_url, api_url, host_config, token_ref_id) VALUES ('forgejo','forgejo','` + fj.srv.URL + `','` + fj.srv.URL + `',
			'{"url_key":"forgejo_url","repo_key":"repo","token_env":"FORGEJO_TOKEN"}', (SELECT id FROM ao.secret_refs WHERE name='codehosts/forgejo/token'))`,
	} {
		if _, err := w.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	c, a := w.admin(t, true)
	a.Connectors = &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
	return w, fj, a, func(path, body string) (int, string) { return post(c, path, body) }
}

func (w *world) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := w.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// A project on a code host: the connector call is built from the host (its address, the picked repository) and gets the HOST's token only. The keys the row keeps for a
// rollback (here a stale address, another repository and the project's own token) are not read. Taken off the host, the same row's kept keys are read again: the project's
// own token and its own repository.
func TestAProjectOnACodeHostGetsTheHostsConfigAndToken(t *testing.T) {
	w, fj, _, call := codeHostWorld(t)
	w.exec(t, `UPDATE ao.projects SET connector='forgejo', connector_config=$1::jsonb, code_host_id=(SELECT id FROM ao.code_hosts WHERE name='forgejo'), repo='acme/app' WHERE slug='demo'`,
		`{"forgejo_url":"http://127.0.0.1:1","repo":"old/repo","base":"main","secrets":{"FORGEJO_TOKEN":"projects/demo/forgejo-token/token"}}`)
	code, out := call("/connector/demo/health", "{}")
	if code != 200 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("health: %d %s", code, out)
	}
	saw := fj.saw()
	if !strings.Contains(saw, "GET /api/v1/repos/acme/app host") || strings.Contains(saw, "project") || strings.Contains(saw, "old/repo") {
		t.Fatalf("the host's config and token were not the ones used:\n%s", saw)
	}
	if strings.Contains(out, hostToken) || strings.Contains(w.q(`(SELECT string_agg(summary,' ') FROM ao.history)`), hostToken) {
		t.Fatal("the host token is in the answer or the journal")
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE 'secret codehosts/forgejo/token handed to the connector of demo%')`); n != "1" {
		t.Fatalf("the hand-out is not on record: %s", n)
	}
	code, out = call("/git/demo", "{}")
	var g GitRemote
	json.Unmarshal([]byte(out), &g)
	if code != 200 || !g.OK || g.URL != fj.srv.URL+"/acme/app.git" || g.Token != hostToken || g.Base != "main" {
		t.Fatalf("git remote: %d %s", code, out)
	}
	fj.reset()
	w.exec(t, `UPDATE ao.projects SET code_host_id=NULL, repo=NULL WHERE slug='demo'`) // configured by hand again: the kept keys, as the binary before 0730 reads them
	if code, out = call("/connector/demo/health", "{}"); code != 502 || !strings.Contains(out, "127.0.0.1:1") {
		t.Fatalf("by hand, the row's own address is called: %d %s", code, out)
	}
}

// The rollback (the 0730 caveat): a NEW project picks the host (its row had no hand-made config); the assignment fills the host keys it lacks (KeptForRollback). A previous
// binary does not read code_host_id: the same row read the legacy way (code_host_id NULL) still calls the host's repository with the host's token, which the one rule lets a
// connector have (shared, connector only).
func TestAnAssignedProjectStillWorksForTheBinaryBefore(t *testing.T) {
	w, fj, a, call := codeHostWorld(t)
	h, err := a.codeHost(context.Background(), `h.name=$1`, "forgejo")
	if err != nil {
		t.Fatal(err)
	}
	cfg := integrations.KeptForRollback(h, "acme/app", "", map[string]any{})
	b, _ := json.Marshal(cfg)
	w.exec(t, `UPDATE ao.projects SET connector='forgejo', connector_config=$1::jsonb, code_host_id=$2, repo='acme/app' WHERE slug='demo'`, string(b), h.ID)
	if code, out := call("/connector/demo/health", "{}"); code != 200 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("on the host: %d %s", code, out)
	}
	w.exec(t, `UPDATE ao.projects SET code_host_id=NULL, repo=NULL WHERE slug='demo'`)
	fj.reset()
	if code, out := call("/connector/demo/health", "{}"); code != 200 || !strings.Contains(out, `"ok": true`) || !strings.Contains(fj.saw(), "GET /api/v1/repos/acme/app host") {
		t.Fatalf("read the legacy way: %d %s\n%s", code, out, fj.saw())
	}
}

// A project-scoped token stays its project's: another project whose hand-made config names demo's token is refused, as before; the host's own token is shared and reaches a
// connector of any project, never a run.
func TestAProjectsTokenIsStillRefusedToAnother(t *testing.T) {
	w, _, _, call := codeHostWorld(t)
	w.exec(t, `UPDATE ao.projects SET connector='forgejo', connector_config=$1::jsonb WHERE slug='second'`,
		`{"forgejo_url":"http://127.0.0.1:1","repo":"acme/app","secrets":{"FORGEJO_TOKEN":"projects/demo/forgejo-token/token"}}`)
	if code, out := call("/connector/second/health", "{}"); code != 403 || !strings.Contains(out, "belongs to project") {
		t.Fatalf("another project's token: %d %s", code, out)
	}
	if _, err := RunSecretRef(context.Background(), w.pool, mustID(t, w, "codehosts/forgejo/token"), "demo"); err == nil {
		t.Fatal("the host token, connector only, was offered to a run")
	}
}

func mustID(t *testing.T, w *world, name string) int64 {
	var id int64
	if err := w.pool.QueryRow(context.Background(), `SELECT id FROM ao.secret_refs WHERE name=$1`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// PAR-207: the update reads "lacks read:issue", writes a new token the way the page does, and the next check sees it at once, though the broker keeps vault values for a minute.
func TestANewHostTokenIsSeenAtOnceByTheNextCheck(t *testing.T) {
	w, fj, a, _ := codeHostWorld(t)
	fj.noIssues, fj.newToken = hostToken, "01234567"+"89abcdef0123456789abcdef01234567"
	if w.b.Vault.CacheTTL != 0 {
		t.Fatalf("the broker's vault client must keep its default cache here, not %s", w.b.Vault.CacheTTL)
	}
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go a.Serve(ctx, sock)
	waitSock(sock)
	adm := AdminClient{Sock: sock}
	svc := &service.CodeHosts{UoW: store.UnitOfWork{DB: w.pool}, Broker: CodeHostBroker{C: adm}, Vault: CredentialVault{C: adm}, GlobalMount: "agent_orchestrator"}
	before, err := svc.Check(ctx, "forgejo")
	if err != nil || !before.OK || len(before.Lacks) != 1 || before.Lacks[0] != "read:issue" {
		t.Fatalf("with the old token: %+v %v", before, err)
	}
	var actor int64
	if err := w.pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	after, err := svc.SetToken(ctx, actor, "forgejo", fj.newToken)
	if err != nil || !after.OK || after.Lacks == nil || len(after.Lacks) != 0 {
		t.Fatalf("right after the new token: %+v %v", after, err)
	}
}

// POST /codehost/<name>/<verb>: host_check and repo_list run with the host's address and token in the code host's work directory; any other verb is refused; a host with no
// token is refused in words; the token is never in the answer.
func TestTheHostVerbsRunWithTheHostsToken(t *testing.T) {
	w, fj, _, call := codeHostWorld(t)
	code, out := call("/codehost/forgejo/host_check", "")
	if code != 200 || !strings.Contains(out, `"bot_login": "paranoia-bot"`) || strings.Contains(out, hostToken) {
		t.Fatalf("host_check: %d %s", code, out)
	}
	if !strings.Contains(fj.saw(), "GET /api/v1/user host") {
		t.Fatalf("calls: %s", fj.saw())
	}
	code, out = call("/codehost/forgejo/repo_create", `{"name":"hello"}`) // the one host verb with an input: the new repository's name
	fj.mu.Lock()
	made := append([]map[string]any{}, fj.made...)
	fj.mu.Unlock()
	if code != 200 || !strings.Contains(out, `"repo": "paranoia-bot/hello"`) || len(made) != 1 || made[0]["name"] != "hello" || !strings.Contains(fj.saw(), "POST /api/v1/user/repos host") || strings.Contains(out, hostToken) {
		t.Fatalf("repo_create: %d %s %v", code, out, made)
	}
	if code, out := call("/codehost/forgejo/repo_create", `{}`); code != 400 || !strings.Contains(out, "name") {
		t.Fatalf("repo_create without a name: %d %s", code, out)
	}
	for verb, want := range map[string]int{"merge": 400, "health": 400, "manifest": 400} {
		if code, _ := call("/codehost/forgejo/"+verb, ""); code != want {
			t.Errorf("%s: %d", verb, code)
		}
	}
	if code, _ := call("/codehost/nope/host_check", ""); code != 404 {
		t.Errorf("a missing host: %d", code)
	}
	w.exec(t, `UPDATE ao.code_hosts SET token_ref_id=NULL`)
	if code, out := call("/codehost/forgejo/host_check", ""); code != 409 || !strings.Contains(out, "no bot token") {
		t.Errorf("no token: %d %s", code, out)
	}
}

// POST /codehost-webhook/<project>: with no secret in the vault the broker makes one, and the hook it hands the module carries exactly that secret and the listener's address;
// the answer never carries it; asked again, the same secret is used. Without a listener, or for a project configured by hand, it is refused in words (poll-only).
func TestTheWebhookIsMadeWithTheBrokersSecret(t *testing.T) {
	w, fj, a, call := codeHostWorld(t)
	w.exec(t, `UPDATE ao.projects SET connector='forgejo', connector_config='{}', code_host_id=(SELECT id FROM ao.code_hosts WHERE name='forgejo'), repo='acme/app' WHERE slug='demo'`)
	if code, out := call("/codehost-webhook/demo", ""); code != 409 || !strings.Contains(out, "no webhook listener") {
		t.Fatalf("no listener: %d %s", code, out)
	}
	a.WebhookAddr = "127.0.0.1:8313"
	code, out := call("/codehost-webhook/demo", "")
	if code != 200 || !strings.Contains(out, `"created": true`) {
		t.Fatalf("webhook: %d %s", code, out)
	}
	w.bao.mu.Lock()
	secret, _ := w.bao.data["agent_orchestrator/services/forgejo-webhook"]["secret"].(string)
	w.bao.mu.Unlock()
	fj.mu.Lock()
	hook := fj.hooks[0]
	fj.mu.Unlock()
	cfg, _ := hook["config"].(map[string]any)
	if len(secret) != 64 || cfg["secret"] != secret || cfg["url"] != "http://127.0.0.1:8313"+WebhookPath || strings.Contains(out, secret) {
		t.Fatalf("secret %q hook %v answer %s", secret, hook, out)
	}
	if code, _ := call("/codehost-webhook/demo", ""); code != 200 {
		t.Fatal("asked again")
	}
	w.bao.mu.Lock()
	again, _ := w.bao.data["agent_orchestrator/services/forgejo-webhook"]["secret"].(string)
	w.bao.mu.Unlock()
	if again != secret {
		t.Fatal("the webhook secret was made again")
	}
	w.exec(t, `UPDATE ao.projects SET code_host_id=NULL, repo=NULL WHERE slug='demo'`)
	if code, out := call("/codehost-webhook/demo", ""); code != 409 || !strings.Contains(out, "configured by hand") {
		t.Fatalf("by hand: %d %s", code, out)
	}
}
