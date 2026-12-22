package broker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
)

const modelKey = "provider-key-ABCDEF123456" // the key the fixture's vault holds for the provider

// seen is what a fake model provider got.
type seen struct {
	mu   sync.Mutex
	reqs []*http.Request
	body []string
}

func (s *seen) add(r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs, s.body = append(s.reqs, r), append(s.body, string(b))
	s.mu.Unlock()
}
func (s *seen) n() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.reqs) }

// modelWorld is a served run whose provider is a fake model API (handler h) at /api/v1, so the base URL has a path of its own.
func modelWorld(t *testing.T, auth string, h http.HandlerFunc) (*world, *seen) {
	t.Helper()
	return modelWorldWith(t, auth, false, h)
}

// modelWorldWith is modelWorld with the broker's production rule for the model route when strict (no private address, https only).
func modelWorldWith(t *testing.T, auth string, strict bool, h http.HandlerFunc) (*world, *seen) {
	t.Helper()
	w := newWorld(t, opts{mode: "rw"})
	w.strictModel = strict
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(context.Background())
		s.add(r)
		r2.Body = nil
		h(rw, r2)
	}))
	t.Cleanup(srv.Close)
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.providers SET base_url=$1, auth=$2 WHERE name='fakeprov'`, srv.URL+"/api/v1", auth); err != nil {
		t.Fatal(err)
	}
	w.serve()
	return w, s
}

func (w *world) model(method, path string, hdr map[string]string, body string) (*http.Response, error) {
	req, _ := http.NewRequest(method, "http://broker"+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return w.httpc().Do(req)
}

// The run's environment holds a placeholder, never the key; the grant, the hand-out and the journal have no value; nothing of the run is a held secret.
func TestTheModelKeyNeverEntersTheRunsEnvironment(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	c, _ := w.admin(t, false)
	code, out := post(c, "/runenv/"+w.key, "")
	var got contract.RunSecrets
	json.Unmarshal([]byte(out), &got)
	if code != 200 || got.Env["PROVIDER_API_KEY"] == "" || strings.Contains(out, modelKey) {
		t.Fatalf("runenv %d: the key is in the run's environment, or the placeholder is missing: %v", code, got.Env)
	}
	g, err := BuildGrant(context.Background(), w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.heldSecrets()) != 0 {
		t.Errorf("the run holds secrets: %v", g.heldSecrets())
	}
	if all := w.q(`(SELECT coalesce(string_agg(summary,' '),'') FROM ao.history)||(SELECT grant_json::text FROM ao.runs WHERE id=$1)`, w.runID); strings.Contains(all, modelKey) {
		t.Error("the key value is in the journal or the grant")
	}
}

// A request through the run's /model route reaches the provider's base URL with the credential added in the header of the sign-in kind, the run's own placeholder replaced, and nothing
// else changed; the first use is on record by name.
func TestAModelRequestCarriesTheKeyUpstream(t *testing.T) {
	for _, tc := range []struct{ auth, header, want string }{
		{"bearer", "Authorization", "Bearer " + modelKey},
		{"anthropic_key", "X-Api-Key", modelKey},
	} {
		t.Run(tc.auth, func(t *testing.T) {
			w, s := modelWorld(t, tc.auth, func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte(`{"ok":true}`)) })
			resp, err := w.model("POST", "/model/chat/completions?stream=1", map[string]string{"Authorization": "Bearer placeholder", "X-Api-Key": "placeholder", "Anthropic-Beta": "oauth-2025-04-20", "Content-Type": "application/json"}, `{"model":"m"}`)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(b) != `{"ok":true}` || s.n() != 1 {
				t.Fatalf("%d %s, upstream got %d", resp.StatusCode, b, s.n())
			}
			r := s.reqs[0]
			other := "X-Api-Key"
			if tc.header == other {
				other = "Authorization"
			}
			if r.URL.Path != "/api/v1/chat/completions" || r.URL.RawQuery != "stream=1" || s.body[0] != `{"model":"m"}` || r.Header.Get(tc.header) != tc.want || r.Header.Get(other) != "" || r.Header.Get("Anthropic-Beta") != "oauth-2025-04-20" {
				t.Errorf("upstream got %s ?%s body %q, %s=%q, %s=%q, beta=%q", r.URL.Path, r.URL.RawQuery, s.body[0], tc.header, r.Header.Get(tc.header), other, r.Header.Get(other), r.Header.Get("Anthropic-Beta"))
			}
			if h := w.q(`(SELECT count(*) FROM ao.history WHERE kind='secret' AND action='secret.used' AND summary LIKE 'provider key prov-key used by the broker%' AND summary NOT LIKE '%ABCDEF%')`); h != "1" {
				t.Errorf("the use is not on record once, by name: %s", h)
			}
		})
	}
}

// A streamed answer passes through chunk by chunk: the client has the first chunk while the provider is still holding the second.
func TestAStreamedModelAnswerPassesThroughChunkByChunk(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	w, _ := modelWorld(t, "anthropic_key", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.Write([]byte("data: one\n\n"))
		rw.(http.Flusher).Flush()
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
		rw.Write([]byte("data: two\n\n"))
	})
	resp, err := w.model("POST", "/model/v1/messages", nil, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	n, err := resp.Body.Read(buf)
	if err != nil || string(buf[:n]) != "data: one\n\n" {
		t.Fatalf("the first chunk did not arrive while the second was held: %q %v", buf[:n], err)
	}
	once.Do(func() { close(release) })
	rest, _ := io.ReadAll(resp.Body)
	if string(rest) != "data: two\n\n" {
		t.Errorf("second chunk: %q", rest)
	}
}

// A run reaches only its own grant's provider, with its own key; a path that climbs out of the base URL, a route that is not /model and a run whose key is not the broker's are refused.
func TestARunCanOnlyUseItsOwnGrantsProvider(t *testing.T) {
	ok := func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("a")) }
	a, sa := modelWorld(t, "bearer", ok)
	b, sb := modelWorld(t, "bearer", ok)
	b.bao.set("agent_orchestrator", "ci/prov", map[string]any{"api_key": "other-runs-key-0123456789"})
	for _, w := range []*world{a, b} {
		resp, err := w.model("GET", "/model/models", nil, "")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if sa.n() != 1 || sb.n() != 1 || sa.reqs[0].Header.Get("Authorization") != "Bearer "+modelKey || sb.reqs[0].Header.Get("Authorization") != "Bearer other-runs-key-0123456789" {
		t.Fatalf("each run must reach its own provider with its own key: a=%d b=%d", sa.n(), sb.n())
	}
	for _, p := range []string{"/model/.%2e/x", "/model/%2e%2e/x", "/model/a%2fb", "/modelx/models", "/models"} {
		resp, err := a.model("GET", p, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if sa.n() != 1 {
		t.Errorf("a refused path still reached the provider: %d requests", sa.n())
	}
	c, _ := b.pool.Exec(context.Background(), `UPDATE ao.providers SET secret_ref_id=NULL WHERE name='fakeprov'`)
	_ = c
	b.restart()
	resp, err := b.model("GET", "/model/models", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || sb.n() != 1 {
		t.Errorf("a run without a broker-held key: %d, provider saw %d", resp.StatusCode, sb.n())
	}
}

// The subscription token is never swapped by a proxy: a run of an anthropic_oauth provider is given the token as environment, holds it (so it gets no open egress), and /model refuses it.
func TestTheSubscriptionTokenIsNotProxied(t *testing.T) {
	w, s := modelWorld(t, "anthropic_oauth", func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("x")) })
	c, _ := w.admin(t, false)
	code, out := post(c, "/runenv/"+w.key, "")
	var got contract.RunSecrets
	json.Unmarshal([]byte(out), &got)
	if code != 200 || got.Env["CLAUDE_CODE_OAUTH_TOKEN"] != modelKey {
		t.Fatalf("runenv %d: the run does not get its token as environment: %v", code, got.Env)
	}
	g, err := BuildGrant(context.Background(), w.pool, w.key)
	if err != nil || len(g.heldSecrets()) != 1 {
		t.Errorf("the run holds the token, so it is a held secret: %v %v", g.heldSecrets(), err)
	}
	resp, err := w.model("POST", "/model/v1/messages", nil, "{}")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 || s.n() != 0 {
		t.Errorf("/model for a subscription token: %d, provider saw %d", resp.StatusCode, s.n())
	}
}

// An upstream that echoes the credential it was given (a misbehaving or hostile provider, or a proxy in front of one) cannot deliver the key to the run: not in the body, not split across
// two chunks, not in a header, not in a cookie.
func TestAnEchoingProviderCannotDeliverTheKeyToTheRun(t *testing.T) {
	for _, auth := range []string{"bearer", "anthropic_key"} {
		t.Run(auth, func(t *testing.T) {
			w, _ := modelWorld(t, auth, func(rw http.ResponseWriter, r *http.Request) {
				k := r.Header.Get("X-Api-Key") + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				rw.Header().Set("X-Echo-Auth", "Bearer "+k)
				rw.Header().Set("Set-Cookie", "session="+k+"; Path=/")
				rw.Header().Set("Content-Type", "text/event-stream")
				rw.Write([]byte("data: echo " + k + "\n\n"))
				rw.(http.Flusher).Flush()
				rw.Write([]byte("data: split " + k[:10]))
				rw.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond)
				rw.Write([]byte(k[10:] + "\n\n"))
			})
			resp, err := w.model("POST", "/model/v1/messages", nil, "{}")
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var seen strings.Builder
			seen.Write(b)
			for k, v := range resp.Header {
				seen.WriteString(k + ": " + strings.Join(v, ",") + "\n")
			}
			if strings.Contains(seen.String(), "ABCDEF123456") {
				t.Errorf("the key reached the run: %q", seen.String())
			}
			if !strings.Contains(string(b), "data: echo") || !strings.Contains(string(b), "data: split") {
				t.Errorf("the rest of the answer must pass through: %q", b)
			}
		})
	}
}

// The key is a value the broker scrubs for the run (a tool call's arguments, /redact) although the run does not hold it.
func TestTheProxiedKeyIsStillInTheRunsScrubList(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	c, _ := w.admin(t, false)
	code, out := post(c, "/redact/"+w.key, "the key is "+modelKey+" ok")
	if code != 200 || strings.Contains(out, "ABCDEF123456") {
		t.Errorf("redact: %d %s", code, out)
	}
	g, _ := BuildGrant(context.Background(), w.pool, w.key)
	if g.HoldsSecrets() {
		t.Error("the run does not hold the key: HoldsSecrets must stay false")
	}
}

// The placeholder is one plain string for every kind, not shaped like a key.
func TestThePlaceholderIsNotShapedLikeAKey(t *testing.T) {
	for _, auth := range []string{"bearer", "anthropic_key"} {
		w := newWorld(t, opts{mode: "rw"})
		w.pool.Exec(context.Background(), `UPDATE ao.providers SET auth=$1 WHERE name='fakeprov'`, auth)
		w.serve()
		c, _ := w.admin(t, false)
		_, out := post(c, "/runenv/"+w.key, "")
		var got contract.RunSecrets
		json.Unmarshal([]byte(out), &got)
		for _, v := range got.Env {
			if v != "held-by-the-broker" {
				t.Errorf("%s: placeholder %q", auth, v)
			}
		}
		if len(got.Env) != 1 {
			t.Errorf("%s: env %v", auth, got.Env)
		}
	}
}

// The broker's own dial refuses a private address, loopback and the rest at the moment of the connection (what the name resolved to), and plain http: a provider row cannot turn the model
// route into a way to the box or its networks.
func TestTheModelDialRefusesPrivateAddressesAndPlainHttp(t *testing.T) {
	w, s := modelWorldWith(t, "bearer", true, func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("x")) })
	resp, err := w.model("POST", "/model/v1/messages", nil, "{}")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 || s.n() != 0 {
		t.Errorf("a provider on loopback over http: %d, the provider saw %d", resp.StatusCode, s.n())
	}
	for _, u := range []string{"http://203.0.113.9/v1", "https://127.0.0.1:1/v1", "https://[::1]:1/v1", "https://169.254.169.254/v1", "https://100.100.1.1/v1", "https://10.1.2.3/v1", "https://[fd00::1]/v1"} {
		w.pool.Exec(context.Background(), `UPDATE ao.providers SET base_url=$1 WHERE name='fakeprov'`, u)
		w.restart()
		resp, err := w.model("POST", "/model/v1/messages", nil, "{}")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 502 && resp.StatusCode != 403 || strings.Contains(string(b), "ABCDEF") {
			t.Errorf("%s: %d %s", u, resp.StatusCode, b)
		}
	}
}

// A path with an empty or dot segment is refused by the route's own rule (the server's mux would redirect it to the clean form first); a trailing slash is the provider's own.
func TestAnEmptySegmentInAModelPathIsRefused(t *testing.T) {
	for _, p := range []string{"/model/a//b", "/model//a", "/model/a/./b", "/model/a/%2E%2e/b"} {
		in, _ := url.Parse(p)
		if _, err := modelTarget("https://models.example/api/v1", in, false); err == nil {
			t.Errorf("%s was accepted", p)
		}
	}
	u, err := modelTarget("https://models.example/api/v1/", &url.URL{Path: "/model/chat/", RawQuery: "a=1"}, false)
	if err != nil || u.String() != "https://models.example/api/v1/chat/?a=1" {
		t.Errorf("a trailing slash: %v %v", u, err)
	}
}

// A kind the broker does not proxy is refused in words, whatever the grant says.
func TestAKindOtherThanKeyOrBearerIsRefusedByTheModelRoute(t *testing.T) {
	lr := &liveRun{b: &Broker{}, grant: Grant{Provider: ProviderGrant{Auth: "anthropic_oauth", Proxied: true, EnvName: "X", BaseURL: "https://api.example/v1", Key: &SecretRef{Name: "k"}}}}
	rec := httptest.NewRecorder()
	lr.modelProxy().ServeHTTP(rec, httptest.NewRequest("POST", "/model/v1/messages", strings.NewReader("{}")))
	if rec.Code != http.StatusForbidden {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A model request body is bounded at 64 MB.
func TestAModelRequestBodyIsBoundedAt64MB(t *testing.T) {
	w, s := modelWorld(t, "bearer", func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("x")) })
	resp, err := w.model("POST", "/model/v1/messages", nil, strings.Repeat("a", 65<<20))
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("a 65 MB body was forwarded: %d, provider saw %d request", resp.StatusCode, s.n())
		}
	}
}
