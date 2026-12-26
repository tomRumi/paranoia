package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// stubHost is the Forgejo API endpoints of the code host verbs (design v3 M3 §5.1), answering with bodies captured from a real Forgejo 15.0.11 (testdata/forgejo: version,
// user, user-403-scope, user-401, user-repos, hooks, hooks-403; host names replaced). Its token rule is Forgejo's as seen live: an unknown token is a 401 even on /version, a
// token without read:user a 403 that names the scope on /user and /user/repos, and only an admin of a repository may list or make its hooks.
type stubHost struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	tokens    map[string]string // token -> "full" (write:repository, read:user, read:issue), "noissue" (no read:issue) or "repo" (write:repository only)
	admin     map[string]bool   // repositories the bot is an admin of
	hooks     map[string][]map[string]any
	repos     []map[string]any // what /user/repos lists (default: the captured page)
	created   []map[string]any // the bodies POST /user/repos took
	calls     []string
	lastBody  map[string]any
	issueCode int
}

func newStubHost(t *testing.T) *stubHost {
	h := &stubHost{t: t, issueCode: 200, tokens: map[string]string{"tok-full": "full", "tok-repo": "repo", "tok-noissue": "noissue"}, admin: map[string]bool{"acme/app": true}, hooks: map[string][]map[string]any{}}
	var page []map[string]any
	readFixture(t, "user-repos", &page)
	h.repos = page
	h.srv = httptest.NewServer(h)
	t.Cleanup(h.srv.Close)
	return h
}

func readFixture(t *testing.T, name string, into any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "forgejo", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatal(err)
	}
}

func (h *stubHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, r.Method+" "+r.URL.RequestURI())
	say := func(code int, fixture string, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if fixture != "" {
			var m any
			readFixture(h.t, fixture, &m)
			body = m
		}
		if body != nil {
			json.NewEncoder(w).Encode(body)
		}
	}
	kind := h.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "token ")]
	if kind == "" {
		say(401, "user-401", nil)
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	h.lastBody = in
	p := strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch {
	case p == "/version":
		say(200, "version", nil)
	case (p == "/user" || p == "/user/repos") && kind == "repo":
		say(403, "user-403-scope", nil)
	case p == "/user":
		say(200, "user", nil)
	case p == "/user/repos" && r.Method == "POST": // Forgejo's createCurrentUserRepo (swagger of 15.0.11: 201, 409 name taken, 422 invalid name)
		name, _ := in["name"].(string)
		for _, x := range h.repos {
			if strings.EqualFold(fmt.Sprint(x["full_name"]), "paranoia-bot/"+name) {
				say(409, "", map[string]any{"message": "The repository with the same name already exists."})
				return
			}
		}
		if name == ".." || name == "" {
			say(422, "", map[string]any{"message": "name is invalid: [Name]: name is not valid"})
			return
		}
		h.created = append(h.created, in)
		repo := map[string]any{"full_name": "paranoia-bot/" + name, "default_branch": in["default_branch"], "permissions": map[string]any{"push": true, "admin": true}}
		h.repos = append(h.repos, repo)
		say(201, "", repo)
	case p == "/user/repos":
		var page []map[string]any
		var n int
		fmt.Sscan(r.URL.Query().Get("page"), &n)
		if lo := (n - 1) * 50; lo >= 0 && lo < len(h.repos) {
			page = h.repos[lo:min(lo+50, len(h.repos))]
		}
		say(200, "", append([]map[string]any{}, page...))
	case p == "/repos/search":
		say(200, "", map[string]any{"ok": true, "data": h.repos[:min(1, len(h.repos))]})
	case p == "/repos/issues/search" || strings.HasSuffix(p, "/issues/comments"):
		if kind == "noissue" {
			say(403, "", map[string]any{"message": "token does not have at least one of required scope(s): [read:issue]"})
			return
		}
		say(h.issueCode, "", []any{})
	case strings.HasPrefix(p, "/repos/"):
		rest := strings.TrimPrefix(p, "/repos/")
		parts := strings.SplitN(rest, "/", 4) // owner, name, "hooks", id
		if len(parts) < 3 || parts[2] != "hooks" {
			say(404, "branch-404", nil)
			return
		}
		repo := parts[0] + "/" + parts[1]
		if !h.admin[repo] {
			say(403, "hooks-403", nil)
			return
		}
		switch {
		case r.Method == "GET" && len(parts) == 3:
			say(200, "", append([]map[string]any{}, h.hooks[repo]...))
		case r.Method == "POST" && len(parts) == 3:
			cfg, _ := in["config"].(map[string]any)
			hook := map[string]any{"id": len(h.hooks[repo]) + 1, "type": in["type"], "url": cfg["url"], "events": in["events"], "active": in["active"],
				"config": map[string]any{"url": cfg["url"], "content_type": cfg["content_type"]}} // Forgejo never answers the secret
			h.hooks[repo] = append(h.hooks[repo], hook)
			say(201, "", hook)
		case r.Method == "PATCH" && len(parts) == 4:
			for _, hk := range h.hooks[repo] {
				if fmt.Sprint(hk["id"]) == parts[3] {
					hk["events"] = in["events"]
					say(200, "", hk)
					return
				}
			}
			say(404, "branch-404", nil)
		default:
			say(405, "", map[string]any{"message": "method"})
		}
	default:
		say(404, "branch-404", nil)
	}
}

func hostCall(t *testing.T, r *Runner, h *stubHost, verb, tok string, in map[string]any, extra map[string]string) (map[string]any, error) {
	t.Helper()
	cfg := map[string]any{"forgejo_url": h.srv.URL}
	if repo, ok := in["repo"].(string); ok {
		cfg["repo"] = repo
		delete(in, "repo")
	}
	sec := map[string]string{"FORGEJO_TOKEN": tok}
	for k, v := range extra {
		sec[k] = v
	}
	slug := CodeHostWork
	if verb == "webhook" {
		slug = "p1"
	}
	out, err := r.Run(context.Background(), "forgejo", slug, verb, in, cfg, sec)
	if err != nil {
		return nil, err
	}
	for _, v := range sec {
		if strings.Contains(string(out), v) {
			t.Fatalf("%s: the answer carries a secret: %s", verb, out)
		}
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m, nil
}

// The Forgejo module names host_config in its manifest, and the contract holds it: a code host module is one that offers host_check and says where the address, the
// repository and the token go.
func TestTheForgejoModuleIsACodeHostModule(t *testing.T) {
	r := installExe(t, forgejoExe, "forgejo")
	out, err := r.Run(context.Background(), "forgejo", CatalogWork, "manifest", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := ReadOffered("forgejo", out)
	if o.Err != "" || o.Manifest.HostConfig == nil || o.Manifest.HostConfig.URLKey != "forgejo_url" {
		t.Fatalf("manifest: %s", out)
	}
	for _, v := range []string{"host_check", "repo_list", "webhook", "repo_create"} {
		if !o.Manifest.Offers(v) || !InProfile("code", v) || !ValidVerb(v) {
			t.Fatalf("%s is not offered or not a code verb", v)
		}
	}
	if h := o.Manifest.HostConfig; h.RepoKey != "repo" || h.TokenEnv != "FORGEJO_TOKEN" {
		t.Fatalf("host_config %+v", h)
	}
}

// host_check: the bot's login and the scope the call proved; a token without read:user is refused in Forgejo's words with the scopes to make; an unknown token is said once.
func TestHostCheckSaysWhoTheBotIsAndWhatTheTokenLacks(t *testing.T) {
	h := newStubHost(t)
	r := installExe(t, forgejoExe, "forgejo")
	m, err := hostCall(t, r, h, "host_check", "tok-full", nil, nil)
	if err != nil || m["ok"] != true || m["bot_login"] != "paranoia-bot" || m["api_version"] != "15.0.11+gitea-1.22.0" || fmt.Sprint(m["scopes"]) != "[read:user]" {
		t.Fatalf("ok token: %v %v", err, m)
	}
	m, _ = hostCall(t, r, h, "host_check", "tok-repo", nil, nil)
	if m["ok"] != false || !strings.Contains(fmt.Sprint(m["problems"]), "read:user") || !strings.Contains(fmt.Sprint(m["text"]), "write:repository, read:issue, read:user and write:user") {
		t.Fatalf("no read:user: %v", m)
	}
	m, _ = hostCall(t, r, h, "host_check", "tok-wrong", nil, nil)
	if ps, _ := m["problems"].([]any); m["ok"] != false || len(ps) != 1 || !strings.Contains(fmt.Sprint(ps[0]), "401") {
		t.Fatalf("unknown token: %v", m)
	}
	for _, c := range h.calls {
		if strings.Contains(c, "/hooks") || !strings.HasPrefix(c, "GET ") {
			t.Fatalf("host_check did more than look: %v", h.calls)
		}
	}
}

// PAR-207: a token that may not read comments still works as a host's token, and the check names the right it lacks. When it cannot be told, nothing is claimed.
func TestHostCheckNamesAMissingReadIssueAndKeepsTheHostWorking(t *testing.T) {
	h := newStubHost(t)
	r := installExe(t, forgejoExe, "forgejo")
	check := func(tok string) map[string]any {
		t.Helper()
		m, err := hostCall(t, r, h, "host_check", tok, nil, nil)
		if err != nil || m["ok"] != true {
			t.Fatalf("%s: %v %v", tok, err, m)
		}
		return m
	}
	for _, repos := range []bool{true, false} {
		if !repos {
			h.repos = nil
		}
		if m := check("tok-full"); fmt.Sprint(m["lacks"]) != "[]" || strings.Contains(fmt.Sprint(m["text"]), "read:issue") {
			t.Fatalf("a token with the right: %v", m)
		}
		m := check("tok-noissue")
		if fmt.Sprint(m["lacks"]) != "[read:issue]" || !strings.Contains(fmt.Sprint(m["text"]), "The bot token lacks read:issue: set a new one under") {
			t.Fatalf("a token without the right: %v", m)
		}
	}
	h.issueCode = 500
	if m := check("tok-full"); m["lacks"] != nil {
		t.Fatalf("claimed although it cannot be told: %v", m)
	}
}

// repo_list: every page of /user/repos, only the repositories the bot may push to (archived ones left out), sorted, with their default branch.
func TestRepoListIsWhatTheBotMayPushTo(t *testing.T) {
	h := newStubHost(t)
	r := installExe(t, forgejoExe, "forgejo")
	m, err := hostCall(t, r, h, "repo_list", "tok-full", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(m["repos"]); string(b) != `[{"default_branch":"main","push":true,"repo":"acme/app"}]` {
		t.Fatalf("captured page: %s", b)
	}
	h.repos = nil
	for i := 0; i < 61; i++ {
		h.repos = append(h.repos, map[string]any{"full_name": fmt.Sprintf("o/r%02d", 60-i), "default_branch": "trunk", "permissions": map[string]any{"push": i%3 != 0}, "archived": i == 1})
	}
	m, err = hostCall(t, r, h, "repo_list", "tok-full", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	repos, _ := m["repos"].([]any)
	if len(repos) != 39 || repos[0].(map[string]any)["repo"] != "o/r01" || repos[0].(map[string]any)["default_branch"] != "trunk" {
		t.Fatalf("two pages: %d %v", len(repos), repos[:2])
	}
	if !strings.Contains(strings.Join(h.calls, " "), "page=2") {
		t.Fatalf("the second page was not read: %v", h.calls)
	}
	if _, err := hostCall(t, r, h, "repo_list", "tok-repo", nil, nil); err == nil || !strings.Contains(err.Error(), "read:user") {
		t.Fatalf("a token without read:user: %v", err)
	}
}

// repo_create: POST /user/repos with the name, private, auto_init (so the base branch exists) and the default branch; the answer names owner/name from Forgejo's own reply;
// a name that is taken, a name Forgejo refuses and a token that may not write are each ok false in Forgejo's words, never a failure of the verb.
func TestRepoCreateMakesAPrivateRepositoryWithItsBaseBranch(t *testing.T) {
	h := newStubHost(t)
	r := installExe(t, forgejoExe, "forgejo")
	m, err := hostCall(t, r, h, "repo_create", "tok-full", map[string]any{"name": "hello"}, nil)
	if err != nil || m["ok"] != true || m["repo"] != "paranoia-bot/hello" || m["created"] != true || m["default_branch"] != "main" {
		t.Fatalf("create: %v %v", err, m)
	}
	if len(h.created) != 1 || h.created[0]["name"] != "hello" || h.created[0]["auto_init"] != true || h.created[0]["private"] != true || h.created[0]["default_branch"] != "main" {
		t.Fatalf("the body Forgejo got: %v", h.created)
	}
	m, err = hostCall(t, r, h, "repo_create", "tok-full", map[string]any{"name": "hello"}, nil)
	if err != nil || m["ok"] != false || !strings.Contains(fmt.Sprint(m["detail"]), "already exists: pick it from the list below, or give another name.") {
		t.Fatalf("taken: %v %v", err, m)
	}
	m, err = hostCall(t, r, h, "repo_create", "tok-full", map[string]any{"name": ".."}, nil)
	if err != nil || m["ok"] != false || !strings.Contains(fmt.Sprint(m["detail"]), "not valid") {
		t.Fatalf("invalid: %v %v", err, m)
	}
	m, err = hostCall(t, r, h, "repo_create", "tok-repo", map[string]any{"name": "other"}, nil)
	if err != nil || m["ok"] != false || !strings.Contains(fmt.Sprint(m["detail"]), "write:repository, read:issue, read:user and write:user") || strings.Contains(fmt.Sprint(m["detail"]), "pick it") {
		t.Fatalf("a token without the scope: %v %v", err, m)
	}
	if _, err := hostCall(t, r, h, "repo_create", "tok-full", map[string]any{}, nil); !errors.Is(err, ErrRequest) {
		t.Fatalf("no name: %v", err)
	}
	if !InProfile("code", "repo_create") || !ValidVerb("repo_create") {
		t.Fatal("repo_create is not a code verb")
	}
}

// webhook: made once with the secret and the events the product reads, then kept (brought up to date, never a second one); a bot that is not an admin of the repository gets
// ok false with Forgejo's words. The secret never comes back.
func TestTheWebhookIsMadeOnceOrSaidWhyNot(t *testing.T) {
	h := newStubHost(t)
	r := installExe(t, forgejoExe, "forgejo")
	hook := map[string]string{"WEBHOOK_SECRET": "hook-secret-123"}
	m, err := hostCall(t, r, h, "webhook", "tok-full", map[string]any{"repo": "acme/app", "url": "http://127.0.0.1:8313/forgejo"}, hook)
	if err != nil || m["ok"] != true || m["created"] != true {
		t.Fatalf("make: %v %v", err, m)
	}
	cfg, _ := h.lastBody["config"].(map[string]any)
	if cfg["secret"] != "hook-secret-123" || cfg["url"] != "http://127.0.0.1:8313/forgejo" || h.lastBody["type"] != "forgejo" || !strings.Contains(fmt.Sprint(h.lastBody["events"]), "action_run_success") {
		t.Fatalf("the hook sent: %v", h.lastBody)
	}
	m, err = hostCall(t, r, h, "webhook", "tok-full", map[string]any{"repo": "acme/app", "url": "http://127.0.0.1:8313/forgejo"}, hook)
	if err != nil || m["ok"] != true || m["created"] != false || len(h.hooks["acme/app"]) != 1 {
		t.Fatalf("keep: %v %v %d", err, m, len(h.hooks["acme/app"]))
	}
	m, err = hostCall(t, r, h, "webhook", "tok-full", map[string]any{"repo": "acme/readonly", "url": "http://127.0.0.1:8313/forgejo"}, hook)
	if err != nil || m["ok"] != false || !strings.Contains(fmt.Sprint(m["detail"]), "admin") || !strings.Contains(fmt.Sprint(m["detail"]), "poll-only") {
		t.Fatalf("not an admin: %v %v", err, m)
	}
	if _, err := hostCall(t, r, h, "webhook", "tok-full", map[string]any{"repo": "acme/app"}, hook); !errors.Is(err, ErrRequest) {
		t.Fatalf("no url is a request the contract refuses: %v", err)
	}
	if _, err := hostCall(t, r, h, "webhook", "tok-full", map[string]any{"repo": "acme/app", "url": "http://127.0.0.1:8313/forgejo"}, nil); err == nil || !strings.Contains(err.Error(), "WEBHOOK_SECRET") {
		t.Fatalf("no secret: %v", err)
	}
}

// The contract's word on the new answers and on host_config.
func TestTheCodeHostAnswersAndHostConfigAreHeldToTheContract(t *testing.T) {
	for out, ok := range map[string]bool{
		`{"ok":true,"api_version":"15","bot_login":"bot","scopes":["read:user"],"problems":[]}`: true,
		`{"ok":true,"api_version":"","bot_login":"bot","scopes":null,"problems":[]}`:            true,
		`{"ok":false,"problems":["refused"]}`:                                                   true,
		`{"ok":true,"scopes":[]}`:                                                               false, // no bot
		`{"api_version":"15"}`:                                                                  false,
		`{"ok":"yes"}`:                                                                          false,
	} {
		if err := Validate("host_check", []byte(out)); (err == nil) != ok {
			t.Errorf("host_check %s: %v", out, err)
		}
	}
	for out, ok := range map[string]bool{
		`{"repos":[{"repo":"o/r","push":true,"default_branch":"main"}]}`: true,
		`{"repos":[]}`: true,
		`{"repos":[{"repo":"no-slash","push":true}]}`:        false,
		`{"repos":[{"repo":"o/r"}]}`:                         false,
		`{"text":"none"}`:                                    false,
		`[{"repo":"o/r","push":true}]`:                       false,
		`{"repos":[{"repo":"o/r;rm","push":true}]}`:          false,
		`{"repos":[{"repo":"o/r","push":"yes"}]}`:            false,
		`{"repos":[{"repo":"o/r","push":false}],"text":"1"}`: true,
	} {
		if err := Validate("repo_list", []byte(out)); (err == nil) != ok {
			t.Errorf("repo_list %s: %v", out, err)
		}
	}
	for out, ok := range map[string]bool{`{"ok":true,"created":true,"id":1}`: true, `{"ok":false,"detail":"not an admin"}`: true, `{"ok":false}`: false, `{"created":true}`: false} {
		if err := Validate("webhook", []byte(out)); (err == nil) != ok {
			t.Errorf("webhook %s: %v", out, err)
		}
	}
	hc := `"host_config":{"url_key":"forgejo_url","repo_key":"repo","token_env":"FORGEJO_TOKEN"}`
	for mf, ok := range map[string]bool{
		`{"profile":"code","verbs":["manifest","host_check"],"config_keys":["forgejo_url","repo"],` + hc + `}`:                                         true,
		`{"profile":"code","verbs":["manifest","host_check"],"config_keys":["forgejo_url","repo"]}`:                                                    false, // host_check without host_config
		`{"profile":"code","verbs":["manifest"],"config_keys":["forgejo_url","repo"],` + hc + `}`:                                                      false, // host_config without host_check
		`{"profile":"code","verbs":["manifest","host_check"],"config_keys":["forgejo_url"],` + hc + `}`:                                                false, // repo is not a config key
		`{"verbs":["manifest","check"],"config_keys":["forgejo_url","repo"],` + hc + `}`:                                                               false, // a site connector
		`{"profile":"code","verbs":["manifest","host_check"],"config_keys":["a","b"],"host_config":{"url_key":"a","repo_key":"b","token_env":"PATH"}}`: false,
		`{"profile":"code","verbs":["manifest","host_check"],"config_keys":["a"],"host_config":{"url_key":"a","repo_key":"a","token_env":"T"}}`:        false,
	} {
		if err := Validate("manifest", []byte(mf)); (err == nil) != ok {
			t.Errorf("manifest %s: %v", mf, err)
		}
	}
	if InProfile("site", "host_check") || InProfile("provider", "repo_list") || InProfile("site", "webhook") {
		t.Fatal("a code host verb is in another profile")
	}
}

// A code host at an address that does not answer is answered, not failed: ok false with class "unreachable" (the check's answer, as the providers give it), so the page does not
// blame Paranoia's own helper for a wrong address.
func TestHostCheckAtAnAddressThatDoesNotAnswerIsClassedUnreachable(t *testing.T) {
	r := installExe(t, forgejoExe, "forgejo")
	out, err := r.Run(context.Background(), "forgejo", CodeHostWork, "host_check", nil, map[string]any{"forgejo_url": "http://127.0.0.1:1"}, map[string]string{"FORGEJO_TOKEN": "tok-full"})
	if err != nil {
		t.Fatalf("a dead address must be answered, not a failed exit: %v", err)
	}
	var m map[string]any
	if json.Unmarshal(out, &m) != nil || m["ok"] != false || m["class"] != "unreachable" || !strings.Contains(fmt.Sprint(m["text"]), "does not answer") {
		t.Fatalf("answer: %s", out)
	}
}
