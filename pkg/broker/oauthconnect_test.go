package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// provider is an OAuth provider's token endpoint for the authorization-code grant with PKCE: it trades the code once, only for the verifier of the challenge it was given.
type provider2 struct {
	srv       *httptest.Server
	mu        sync.Mutex
	challenge string
	refresh   string // what it answers with ("" = no refresh token)
	traded    int
}

func newProvider2(t *testing.T) *provider2 {
	p := &provider2{refresh: "rt-from-provider-0123456789"}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p.mu.Lock()
		defer p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("code") != "the-code" || r.PostForm.Get("client_id") != "cid" || r.PostForm.Get("client_secret") != "csecret" ||
			r.PostForm.Get("redirect_uri") != "https://box.example/integrations/oauth/callback" || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		p.traded++
		out := map[string]any{"access_token": "at-secret-value", "token_type": "Bearer", "expires_in": 3600}
		if p.refresh != "" {
			out["refresh_token"] = p.refresh
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func oauthWorld(t *testing.T) (*world, *Broker, *provider2, *bytes.Buffer) {
	t.Helper()
	w := newWorld(t, opts{mode: "ro"})
	p := newProvider2(t)
	w.bao.set("agent_orchestrator", "credentials/drive", map[string]any{"token_url": p.srv.URL, "client_id": "cid", "client_secret": "csecret", "refresh_token": "old", "keepme": "yes"})
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field, kind) VALUES ('credentials/drive/refresh_token','agent_orchestrator/credentials/drive','refresh_token','broker')`,
		`INSERT INTO ao.mcp_servers(name, transport, url, rw_secret_ref_id, ro_strategy, auth_scheme, oauth_auth_url, oauth_scopes) SELECT 'drive','http','https://api.example.com/mcp', id, 'gateway_allowlist', 'oauth_refresh',
			'https://provider.example/authorize', 'drive.readonly offline' FROM ao.secret_refs WHERE name='credentials/drive/refresh_token'`,
	} {
		if _, err := w.pool.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var logs bytes.Buffer
	b := &Broker{Pool: w.pool, Vault: w.bao.client(t, "rid-r", 0), Writer: w.bao.client(t, "rid-w", -1), Log: log.New(&logs, "", 0), OAuthLoopbackHTTP: true}
	return w, b, p, &logs
}

func (w *world) anActor() int64 {
	n, _ := strconv.ParseInt(w.q(`(SELECT min(id) FROM ao.actors)`), 10, 64)
	return n
}

func (w *world) vaultField(f string) any {
	w.bao.mu.Lock()
	defer w.bao.mu.Unlock()
	return w.bao.data["agent_orchestrator/credentials/drive"][f]
}

const cbURL = "https://box.example/integrations/oauth/callback"

// The whole connection against a provider: the authorization address carries the client id, scopes, state and a PKCE challenge but no secret; the code is traded with the verifier; the refresh
// token lands in the credential's entry with its other fields kept; the history says so without the value; and nothing the broker answers or logs holds a token or a secret.
func TestConnectingAnOAuthServerSavesTheRefreshTokenAndRecordsNoValue(t *testing.T) {
	w, b, p, logs := oauthWorld(t)
	ctx := context.Background()
	authURL, verifier, err := b.OAuthAuthURL(ctx, "drive", cbURL, "state-1")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	if u.Host != "provider.example" || q.Get("client_id") != "cid" || q.Get("state") != "state-1" || q.Get("scope") != "drive.readonly offline" || q.Get("redirect_uri") != cbURL ||
		q.Get("code_challenge_method") != "S256" || q.Get("access_type") != "offline" || strings.Contains(authURL, "csecret") || strings.Contains(authURL, verifier) {
		t.Fatalf("the authorization address: %s", authURL)
	}
	p.challenge = q.Get("code_challenge")
	// the wrong verifier, then no refresh token: nothing is saved and nothing is recorded
	if err := b.OAuthExchange(ctx, w.anActor(), "drive", cbURL, "the-code", "not-the-verifier"); err == nil || strings.Contains(err.Error(), "csecret") {
		t.Fatalf("a wrong verifier: %v", err)
	}
	p.refresh = ""
	if err := b.OAuthExchange(ctx, w.anActor(), "drive", cbURL, "the-code", verifier); err == nil || !strings.Contains(err.Error(), "no refresh token") {
		t.Fatalf("an answer with no refresh token: %v", err)
	}
	if w.vaultField("refresh_token") != "old" || w.q(`(SELECT count(*) FROM ao.history WHERE action='credential.connected')`) != "0" {
		t.Fatal("a refused connection changed the vault or the history")
	}
	p.refresh = "rt-from-provider-0123456789"
	if err := b.OAuthExchange(ctx, w.anActor(), "drive", cbURL, "the-code", verifier); err != nil {
		t.Fatal(err)
	}
	if w.vaultField("refresh_token") != p.refresh || w.vaultField("keepme") != "yes" || w.vaultField("client_secret") != "csecret" {
		t.Fatalf("the vault entry after connecting: %v", w.bao.data["agent_orchestrator/credentials/drive"])
	}
	sum := w.q(`(SELECT string_agg(summary, ' | ') FROM ao.history WHERE action='credential.connected')`)
	if !strings.Contains(sum, "credentials/drive/refresh_token") || !strings.Contains(sum, "drive") || strings.Contains(sum, p.refresh) || strings.Contains(sum, "at-secret-value") {
		t.Fatalf("history: %q", sum)
	}
	if strings.Contains(logs.String(), p.refresh) || strings.Contains(logs.String(), "csecret") || strings.Contains(logs.String(), "at-secret-value") {
		t.Fatalf("the broker's log holds a secret: %s", logs.String())
	}
	if w.q(`(SELECT count(*) FROM ao.history WHERE action='credential.connected' AND actor_id=$1)`, w.anActor()) != "1" {
		t.Fatal("the history row is not the owner's")
	}
}

// The admin verbs answer with an address or nothing, never with a token or a secret, and a refusal is in words.
func TestTheOAuthAdminVerbsAnswerWithNoTokenOrSecret(t *testing.T) {
	w, b, p, _ := oauthWorld(t)
	a := &Admin{B: b}
	call := func(verb string, in map[string]any) (int, string) {
		body, _ := json.Marshal(in)
		r := httptest.NewRequest("POST", "/oauth/drive/"+verb, bytes.NewReader(body))
		r.SetPathValue("server", "drive")
		r.SetPathValue("verb", verb)
		rec := httptest.NewRecorder()
		a.oauthVerb(rec, r)
		return rec.Code, rec.Body.String()
	}
	code, body := call("authurl", map[string]any{"redirect_uri": cbURL, "state": "s"})
	var out map[string]string
	json.Unmarshal([]byte(body), &out)
	uq, _ := url.Parse(out["url"])
	p.challenge = uq.Query().Get("code_challenge")
	if code != 200 || out["verifier"] == "" || strings.Contains(body, "csecret") {
		t.Fatalf("authurl: %d %s", code, body)
	}
	if code, body = call("exchange", map[string]any{"by": w.anActor(), "redirect_uri": cbURL, "code": "the-code", "verifier": out["verifier"]}); code != 200 || strings.Contains(body, p.refresh) || strings.Contains(body, "at-secret-value") {
		t.Fatalf("exchange: %d %s", code, body)
	}
	const pasted = "1//pasted-refresh-token-abcdef"
	if code, body = call("store", map[string]any{"by": w.anActor(), "token": pasted}); code != 200 || strings.Contains(body, pasted) || w.vaultField("refresh_token") != pasted {
		t.Fatalf("store: %d %s (vault %v)", code, body, w.vaultField("refresh_token"))
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='credential.connected' AND summary LIKE '%'||$1||'%')`, pasted); n != "0" {
		t.Fatal("the pasted token is in the history")
	}
	if code, body = call("store", map[string]any{"by": w.anActor(), "token": "two words"}); code != 422 || strings.Contains(body, "two words") {
		t.Fatalf("a token with a space: %d %s", code, body)
	}
	if code, _ = call("authurl", map[string]any{"redirect_uri": cbURL, "state": "s"}); code != 200 {
		t.Fatal("authurl again")
	}
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.mcp_servers SET oauth_auth_url='' WHERE name='drive'`); err != nil {
		t.Fatal(err)
	}
	if code, body = call("authurl", map[string]any{"redirect_uri": cbURL, "state": "s"}); code != 422 || !strings.Contains(body, "authorization URL") {
		t.Fatalf("no authorization URL: %d %s", code, body)
	}
}

// A grant is never built that would present a broker login as a plain credential, nor a broker sign-in with another class, whoever wrote the row.
func TestAGrantHoldsABrokerLoginToTheBrokersOwnSignIns(t *testing.T) {
	w, _, _, _ := oauthWorld(t)
	ctx := context.Background()
	var id int64
	if err := w.pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name='drive'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if sg, ok, err := serverGrant(ctx, w.pool, id, false, "rw", "", ""); err != nil || !ok || sg.Cred.Kind != "broker" {
		t.Fatalf("the oauth sign-in with its broker login: %+v %v %v", sg, ok, err)
	}
	for scheme, kind := range map[string]string{"bearer": "broker", "oauth_refresh": "tool"} {
		if _, err := w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET auth_scheme=$1 WHERE id=$2`, scheme, id); err != nil {
			t.Fatal(err)
		}
		if _, err := w.pool.Exec(ctx, `UPDATE ao.secret_refs SET kind=$1 WHERE name='credentials/drive/refresh_token'`, kind); err != nil {
			t.Fatal(err)
		}
		if _, _, err := serverGrant(ctx, w.pool, id, false, "rw", "", ""); err == nil || !strings.Contains(err.Error(), "Broker login") {
			t.Errorf("%s with a %s credential: %v", scheme, kind, err)
		}
	}
}
