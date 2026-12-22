package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tokenEndpoint is an OAuth token endpoint that rotates: a refresh token is good once, and the answer carries the next one. expires is the access token's lifetime in seconds.
type tokenEndpoint struct {
	srv     *httptest.Server
	mu      sync.Mutex
	current string
	seen    []string // the refresh tokens it was asked with, in order
	n       int
	expires int
}

func newTokenEndpoint(t *testing.T, first string, expires int) *tokenEndpoint {
	e := &tokenEndpoint{current: first, expires: expires}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		e.mu.Lock()
		defer e.mu.Unlock()
		rt := r.PostForm.Get("refresh_token")
		e.seen = append(e.seen, rt)
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("client_id") != "cid" || r.PostForm.Get("client_secret") != "csecret" || rt != e.current {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		e.n++
		e.current = fmt.Sprintf("rt%d", e.n+1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"at%d","token_type":"Bearer","expires_in":%d,"refresh_token":%q}`, e.n, e.expires, e.current)
	}))
	t.Cleanup(e.srv.Close)
	return e
}

// memVault is a vault of one entry: the fields of an OAuth credential.
type memVault struct {
	mu sync.Mutex
	f  map[string]string
}

func (v *memVault) Read(_ context.Context, _, _, field string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.f[field], nil
}

func (v *memVault) save(_ context.Context, _, _, field, value string) error {
	v.mu.Lock()
	v.f[field] = value
	v.mu.Unlock()
	return nil
}

func oauthFixture(t *testing.T, expires int) (*tokenEndpoint, *memVault, oauthDeps, *SecretRef) {
	e := newTokenEndpoint(t, "rt1", expires)
	v := &memVault{f: map[string]string{"token_url": e.srv.URL, "client_id": "cid", "client_secret": "csecret", "refresh_token": "rt1"}}
	d := oauthDeps{Vault: v, Save: v.save, HTTP: e.srv.Client()}
	return e, v, d, &SecretRef{Name: "credentials/drive/refresh_token", Mount: "m", Path: "credentials/drive", Field: "refresh_token"}
}

func TestOAuthTradesTheRefreshTokenOnceAndKeepsTheAccessTokenUntilItExpires(t *testing.T) {
	e, _, d, ref := oauthFixture(t, 3600)
	uses := 0
	d.Used = func(context.Context) error { uses++; return nil }
	var o oauthTokens
	for i := 0; i < 3; i++ {
		tok, err := o.token(context.Background(), d, ref)
		if err != nil || tok != "at1" {
			t.Fatalf("call %d: %q, %v", i, tok, err)
		}
	}
	if len(e.seen) != 1 {
		t.Fatalf("the token endpoint was asked %d times (%v), want once: the access token is kept until it expires", len(e.seen), e.seen)
	}
	if uses != 1 {
		t.Fatalf("the use of the credential was recorded %d times, want once per trade", uses)
	}
}

func TestOAuthWritesARotatedRefreshTokenBackAndUsesItNext(t *testing.T) {
	e, v, d, ref := oauthFixture(t, 1) // an access token that is already too old to keep: every call trades again
	var o oauthTokens
	for i, want := range []string{"at1", "at2", "at3"} {
		tok, err := o.token(context.Background(), d, ref)
		if err != nil || tok != want {
			t.Fatalf("call %d: %q, %v", i, tok, err)
		}
	}
	if strings.Join(e.seen, ",") != "rt1,rt2,rt3" {
		t.Fatalf("the endpoint was asked with %v: each exchange must present the token the last one rotated to", e.seen)
	}
	if v.f["refresh_token"] != "rt4" {
		t.Fatalf("the vault holds %q, want the last rotated token rt4", v.f["refresh_token"])
	}
}

func TestOAuthReportsAFailedVaultWriteAndRetriesItWithoutTradingAgain(t *testing.T) {
	e, v, d, ref := oauthFixture(t, 3600)
	fail := true
	d.Save = func(ctx context.Context, m, p, f, val string) error {
		if fail {
			return errors.New("vault says no")
		}
		return v.save(ctx, m, p, f, val)
	}
	var o oauthTokens
	_, err := o.token(context.Background(), d, ref)
	if err == nil || !strings.Contains(err.Error(), "could not be saved") || strings.Contains(err.Error(), "rt2") || strings.Contains(err.Error(), "at1") {
		t.Fatalf("a failed vault write must be an error that names no token: %v", err)
	}
	fail = false
	tok, err := o.token(context.Background(), d, ref)
	if err != nil || tok != "at1" {
		t.Fatalf("after the vault is back: %q, %v", tok, err)
	}
	if len(e.seen) != 1 || v.f["refresh_token"] != "rt2" {
		t.Fatalf("the rotated token must be saved by the retry, with no second trade (the old token is burnt): asked %v, vault %q", e.seen, v.f["refresh_token"])
	}
}

func TestOAuthSaysWhyInWordsThatCarryNoSecret(t *testing.T) {
	_, v, d, ref := oauthFixture(t, 3600)
	v.f["refresh_token"] = "stale"
	var o oauthTokens
	_, err := o.token(context.Background(), d, ref)
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") || strings.Contains(err.Error(), "stale") || strings.Contains(err.Error(), "csecret") {
		t.Fatalf("a refused refresh token: %v", err)
	}
	delete(v.f, "client_secret")
	if _, err = o.token(context.Background(), d, ref); err == nil || !strings.Contains(err.Error(), "client_secret") {
		t.Fatalf("a missing field must be named: %v", err)
	}
}

func TestOAuthTakesAnotherRefreshTokenTheOwnerPutInTheVault(t *testing.T) {
	e, v, d, ref := oauthFixture(t, 3600)
	var o oauthTokens
	if _, err := o.token(context.Background(), d, ref); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.current = "owner-new"
	e.mu.Unlock()
	v.f["refresh_token"] = "owner-new"
	if tok, err := o.token(context.Background(), d, ref); err != nil || tok != "at2" {
		t.Fatalf("after the owner replaced the refresh token: %q, %v", tok, err)
	}
}

// The gateway's transport presents the access token as the bearer, through the real vault client and the writer role.
func TestTheGatewayPresentsTheOAuthAccessTokenAndSavesTheRotation(t *testing.T) {
	e := newTokenEndpoint(t, "rt1", 3600)
	bao := newBao(t)
	bao.set("agent_orchestrator", "credentials/drive", map[string]any{"token_url": e.srv.URL, "client_id": "cid", "client_secret": "csecret", "refresh_token": "rt1", "note": "kept"})
	var got string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer up.Close()
	b := &Broker{Vault: bao.client(t, "rid-r", 0), Writer: bao.client(t, "rid-w", -1), OAuthLoopbackHTTP: true}
	sg := ServerGrant{Name: "drive", URL: up.URL, Scheme: "oauth_refresh", Cred: &SecretRef{Name: "credentials/drive/refresh_token", Mount: "agent_orchestrator", Path: "credentials/drive", Field: "refresh_token", Kind: "broker"}}
	var refused atomicInt32
	rt := credTransport{b: b, sg: sg, refused: &refused.v, base: http.DefaultTransport}
	req, _ := http.NewRequest("GET", up.URL, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "Bearer at1" {
		t.Fatalf("the back end saw Authorization %q", got)
	}
	bao.mu.Lock()
	f := bao.data["agent_orchestrator/credentials/drive"]
	bao.mu.Unlock()
	if f["refresh_token"] != "rt2" || f["note"] != "kept" || f["client_secret"] != "csecret" {
		t.Fatalf("the vault entry after the rotation: %v (the other fields must stay)", f)
	}
	// no writer role: the rotation cannot be saved, so the call is not made
	b2 := &Broker{Vault: bao.client(t, "rid-r", 0), OAuthLoopbackHTTP: true}
	got = ""
	e.mu.Lock()
	e.current = "rt2"
	e.mu.Unlock()
	req, _ = http.NewRequest("GET", up.URL, nil)
	if _, err := (credTransport{b: b2, sg: sg, refused: &refused.v, base: http.DefaultTransport}).RoundTrip(req); err == nil || !strings.Contains(err.Error(), "could not be saved") || got != "" {
		t.Fatalf("without a writer: err %v, back end saw %q", err, got)
	}
}

type atomicInt32 struct{ v atomic.Int32 }

// slowVault answers a read after a pause, so two calls that read before either has traded are the common case.
type slowVault struct{ *memVault }

func (v slowVault) Read(ctx context.Context, m, p, f string) (string, error) {
	time.Sleep(30 * time.Millisecond)
	return v.memVault.Read(ctx, m, p, f)
}

// Two calls at once on a rotating provider make one trade: the second waits for the first and uses its access token, never the refresh token the first has just retired.
func TestOAuthTwoCallsAtOnceMakeOneTrade(t *testing.T) {
	e, v, d, ref := oauthFixture(t, 3600)
	d.Vault = slowVault{v}
	var o oauthTokens
	var wg sync.WaitGroup
	toks, errs := make([]string, 4), make([]error, 4)
	for i := range toks {
		wg.Add(1)
		go func() { defer wg.Done(); toks[i], errs[i] = o.token(context.Background(), d, ref) }()
	}
	wg.Wait()
	for i := range toks {
		if errs[i] != nil || toks[i] != "at1" {
			t.Fatalf("call %d: %q, %v", i, toks[i], errs[i])
		}
	}
	if len(e.seen) != 1 {
		t.Fatalf("the endpoint was asked with %v, want one trade", e.seen)
	}
}

// A rotated refresh token whose vault write failed is kept when the access token is refused (forget): the next trade presents it, never the retired one.
func TestOAuthKeepsAnUnsavedRotatedTokenWhenTheAccessTokenIsForgotten(t *testing.T) {
	e, v, d, ref := oauthFixture(t, 3600)
	fail := true
	d.Save = func(ctx context.Context, m, p, f, val string) error {
		if fail {
			return errors.New("vault says no")
		}
		return v.save(ctx, m, p, f, val)
	}
	var o oauthTokens
	if _, err := o.token(context.Background(), d, ref); err == nil {
		t.Fatal("the failed write was not reported")
	}
	o.forget(ref) // the back end refused the access token
	fail = false
	tok, err := o.token(context.Background(), d, ref)
	if err != nil || tok != "at2" {
		t.Fatalf("after the vault is back: %q, %v", tok, err)
	}
	if strings.Join(e.seen, ",") != "rt1,rt2" || v.f["refresh_token"] != "rt3" {
		t.Fatalf("the endpoint was asked with %v (want rt1,rt2: the rotated token, not the retired one), vault %q", e.seen, v.f["refresh_token"])
	}
}

// The use of the credential is recorded before the trade, so a trade is never made unrecorded.
func TestOAuthRecordsTheUseBeforeTheTrade(t *testing.T) {
	e, _, d, ref := oauthFixture(t, 3600)
	d.Used = func(context.Context) error { return errors.New("history is down") }
	var o oauthTokens
	if _, err := o.token(context.Background(), d, ref); err == nil || len(e.seen) != 0 {
		t.Fatalf("an unrecorded use: %v, trades %v", err, e.seen)
	}
}

// The token endpoint gets the client secret and the refresh token, so it must be https; http only to this machine, and only where the broker is told it is a test.
func TestTheTokenEndpointMustBeHTTPS(t *testing.T) {
	b, test := &Broker{}, &Broker{OAuthLoopbackHTTP: true}
	ctx := context.Background()
	for _, u := range []string{"http://provider.example/token", "http://127.0.0.1:9/token", "ftp://x/token", "/token", "https://"} {
		if err := b.checkTokenURL(ctx, "drive", u); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
	if err := b.checkTokenURL(ctx, "drive", "https://oauth2.example/token"); err != nil {
		t.Errorf("an https endpoint: %v", err)
	}
	if err := test.checkTokenURL(ctx, "drive", "http://127.0.0.1:9/token"); err != nil {
		t.Errorf("loopback in a test: %v", err)
	}
	if err := test.checkTokenURL(ctx, "drive", "http://provider.example/token"); err == nil {
		t.Error("a non-loopback http endpoint was accepted in a test")
	}
}

// A broker login is never presented by any other sign-in, and a broker sign-in takes no other class: at the moment of use, whatever built the grant. The back end is never reached.
func TestTheGatewayRefusesABrokerLoginForAnyOtherSignIn(t *testing.T) {
	bao := newBao(t)
	bao.set("agent_orchestrator", "credentials/drive", map[string]any{"client_secret": "csecret", "refresh_token": "rt1", "private_key": "KEY"})
	hit := false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer up.Close()
	b := &Broker{Vault: bao.client(t, "rid-r", 0), OAuthLoopbackHTTP: true}
	ref := func(field, kind string) *SecretRef {
		return &SecretRef{Name: "credentials/drive/" + field, Mount: "agent_orchestrator", Path: "credentials/drive", Field: field, Kind: kind}
	}
	for _, c := range []struct {
		why string
		sg  ServerGrant
	}{
		{"a client secret as a bearer", ServerGrant{Name: "x", URL: up.URL, Cred: ref("client_secret", "broker")}},
		{"a refresh token as a bearer", ServerGrant{Name: "x", URL: up.URL, Scheme: "bearer", Cred: ref("refresh_token", "broker")}},
		{"a private key as a password", ServerGrant{Name: "x", URL: up.URL, Scheme: "basic", Cred: ref("private_key", "broker"), User: ref("client_secret", "tool")}},
		{"a tool credential for the oauth sign-in", ServerGrant{Name: "x", URL: up.URL, Scheme: "oauth_refresh", Cred: ref("refresh_token", "tool")}},
		{"a tool credential for the ssh sign-in", ServerGrant{Name: "x", URL: up.URL, Scheme: "ssh_key", Cred: ref("private_key", "tool")}},
	} {
		req, _ := http.NewRequest("GET", up.URL, nil)
		var refused atomicInt32
		if _, err := (credTransport{b: b, sg: c.sg, refused: &refused.v, base: http.DefaultTransport}).RoundTrip(req); err == nil || !strings.Contains(err.Error(), "Broker login") {
			t.Errorf("%s: %v", c.why, err)
		}
	}
	if hit {
		t.Fatal("a back end was reached with a credential it must not get")
	}
	if _, err := b.dialSSH(context.Background(), ServerGrant{Name: "hosts", URL: "builtin://ssh", Scheme: "ssh_key", Cred: ref("private_key", "tool")}, 0); err == nil || !strings.Contains(err.Error(), "Broker login") {
		t.Errorf("the SSH tool with a tool credential: %v", err)
	}
}
