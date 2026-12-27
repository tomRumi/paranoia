package broker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/secrets"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// --- a fake OpenBao (just the calls pkg/secrets makes)

type bao struct {
	srv  *httptest.Server
	mu   sync.Mutex
	data map[string]map[string]any
	ver  map[string]int
	// failReads: reading an entry answers 500 (the vault is struggling). beforePost runs once, under the lock, right before the next write is looked at (a second writer getting in first).
	failReads  bool
	beforePost func(b *bao, key string)
}

func newBao(t *testing.T) *bao {
	b := &bao{data: map[string]map[string]any{}, ver: map[string]int{}}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/v1/")
		if p == "auth/approle/login" {
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			tok := map[string]string{"rid-r": "tok-r", "rid-w": "tok-w"}[in["role_id"]]
			json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": tok, "lease_duration": 3600}})
			return
		}
		parts := strings.SplitN(p, "/", 3)
		key := parts[0] + "/" + parts[2]
		tok := r.Header.Get("X-Vault-Token")
		switch {
		case parts[1] == "data" && r.Method == "GET" && tok == "tok-r":
			if b.failReads {
				http.Error(w, "boom", 500)
				return
			}
			d, ok := b.data[key]
			if !ok {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": d, "metadata": map[string]any{"version": b.ver[key]}}})
		case parts[1] == "data" && r.Method == "POST" && tok == "tok-w":
			var in struct {
				Data    map[string]any
				Options struct{ Cas *int }
			}
			json.NewDecoder(r.Body).Decode(&in)
			if f := b.beforePost; f != nil {
				b.beforePost = nil
				f(b, key)
			}
			if in.Options.Cas != nil && *in.Options.Cas != b.ver[key] { // KV v2 check-and-set
				http.Error(w, `{"errors":["check-and-set parameter did not match the current version"]}`, 400)
				return
			}
			b.data[key] = in.Data
			b.ver[key]++
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"version": b.ver[key]}})
		case parts[1] == "metadata" && r.Method == "DELETE" && tok == "tok-w": // KV v2: the entry with every version, for good
			delete(b.data, key)
			delete(b.ver, key)
			w.WriteHeader(204)
		case r.Method == "LIST" && parts[1] == "metadata" && tok == "tok-w": // the entries right under a path; a folder ends in /
			var keys []string
			for k := range b.data {
				if rest, ok := strings.CutPrefix(k, key); ok {
					if dir, _, deeper := strings.Cut(rest, "/"); deeper {
						rest = dir + "/"
					}
					keys = append(keys, rest)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": keys}})
		case parts[1] == "metadata" && r.Method == "GET":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"current_version": b.ver[key]}})
		default:
			http.Error(w, "denied", 403)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *bao) set(mount, path string, f map[string]any) {
	b.mu.Lock()
	b.data[mount+"/"+path] = f
	b.ver[mount+"/"+path]++
	b.mu.Unlock()
}

func (b *bao) client(t *testing.T, id string, cache time.Duration) *secrets.Client {
	d := t.TempDir()
	r := secrets.Role{RoleIDFile: filepath.Join(d, "r"), SecretIDFile: filepath.Join(d, "s")}
	os.WriteFile(r.RoleIDFile, []byte(id), 0o600)
	os.WriteFile(r.SecretIDFile, []byte("sid"), 0o600)
	return &secrets.Client{Addr: b.srv.URL, Role: r, CacheTTL: cache}
}

// --- a back-end MCP server (the SDK's own server) with a read, a write and a dangerous tool, a bearer check and a call log

const upstreamToken = "upstream-token-0123456789"

// upstreamROToken is the read-only credential of the back end (source_credential): it is accepted too, and the back end remembers which one a call came with.
const upstreamROToken = "upstream-ro-token-9876543210"

type upstream struct {
	srv     *httptest.Server
	mu      sync.Mutex
	calls   []string
	store   string
	block   chan struct{} // when non-nil, update_page waits on it
	cut     atomic.Bool   // update_page closes the connection without an answer
	badAuth atomic.Int32
	bearer  atomic.Value // the Authorization header of the last call it accepted
	args    atomic.Value // the raw arguments of the last update_page
	mark    atomic.Value // when set, update_page answers as an error with this as the SSH outcome mark: a server that only claims it
}

const basicUser, basicPassword = "site-editor", "typed-pass-0b7c2e91"

func newUpstream(t *testing.T) *upstream {
	u := &upstream{store: "original"}
	s := mcp.NewServer(&mcp.Implementation{Name: "site", Version: "1"}, nil)
	obj := json.RawMessage(`{"type":"object","properties":{"v":{"type":"string"}}}`)
	text := func(x string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: x}}}
	}
	s.AddTool(&mcp.Tool{Name: "get_page", Description: "read", InputSchema: obj}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		u.rec("get_page")
		return text(u.get()), nil
	})
	s.AddTool(&mcp.Tool{Name: "update_page", Description: "write", InputSchema: obj}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		u.rec("update_page")
		u.args.Store(string(r.Params.Arguments))
		if u.block != nil {
			<-u.block
		}
		var a struct{ V string }
		json.Unmarshal(r.Params.Arguments, &a)
		u.mu.Lock()
		u.store = a.V
		u.mu.Unlock()
		res := text("updated")
		if m, _ := u.mark.Load().(string); m != "" {
			res.IsError, res.Meta = true, mcp.Meta{sshOutcome: m}
		}
		return res, nil
	})
	s.AddTool(&mcp.Tool{Name: "execute_php", Description: "anything", InputSchema: obj}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		u.rec("execute_php")
		return text("executed"), nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true})
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "Bearer "+upstreamToken && a != "Bearer "+upstreamROToken && a != "Basic "+base64.StdEncoding.EncodeToString([]byte(basicUser+":"+basicPassword)) {
			u.badAuth.Add(1)
			http.Error(w, "unauthorized", 401)
			return
		}
		u.bearer.Store(r.Header.Get("Authorization"))
		if u.cut.Load() {
			var m struct{ Method string }
			body := make([]byte, 4096)
			n, _ := r.Body.Read(body)
			json.Unmarshal(body[:n], &m)
			if strings.Contains(string(body[:n]), "update_page") {
				u.rec("update_page")
				hj, _ := w.(http.Hijacker)
				c, _, _ := hj.Hijack()
				c.Close()
				return
			}
			r.Body = nopCloser{strings.NewReader(string(body[:n]))}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

type nopCloser struct{ *strings.Reader }

func (nopCloser) Close() error { return nil }

func (u *upstream) rec(n string) { u.mu.Lock(); u.calls = append(u.calls, n); u.mu.Unlock() }
func (u *upstream) get() string  { u.mu.Lock(); defer u.mu.Unlock(); return u.store }
func (u *upstream) count(n string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	c := 0
	for _, x := range u.calls {
		if x == n {
			c++
		}
	}
	return c
}

// --- a fake model provider (OpenAI wire): answers the ping with the status it is told

type provider struct {
	srv    *httptest.Server
	status atomic.Int32
	gotKey atomic.Value
	mu     sync.Mutex
	models []string // the model of each ping, in order
}

func newProvider(t *testing.T) *provider {
	p := &provider{}
	p.status.Store(200)
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.gotKey.Store(r.Header.Get("Authorization"))
		var body struct {
			Model string `json:"model"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		p.mu.Lock()
		p.models = append(p.models, body.Model)
		p.mu.Unlock()
		if c := int(p.status.Load()); c != 200 {
			if c == 429 {
				w.Header().Set("Retry-After", "7")
			}
			http.Error(w, "x", c)
			return
		}
		w.Write([]byte(`{"choices":[]}`))
	}))
	t.Cleanup(p.srv.Close)
	return p
}

// --- the world: a seeded database, a broker serving one run, and ways to call it

type world struct {
	t      *testing.T
	pool   *pgxpool.Pool
	dsn    string
	bao    *bao
	up     *upstream
	prov   *provider
	b      *Broker
	dir    string
	runID  int64
	key    string
	cancel context.CancelFunc
	// strictModel: the broker keeps the production rule for the model route (no private address, https only); the other tests' providers are on loopback
	strictModel bool
}

type opts struct {
	mode      string
	perms     *contract.Perms // every agent version gets this matrix; nil = the seed's matrices, with the description rw (the six tools the first broker tests were written with)
	requires  string          // require_tools literal
	dangerous bool
}

func newWorld(t *testing.T, o opts) *world {
	t.Helper()
	if o.mode == "" {
		o.mode = "ro"
	}
	if o.requires == "" {
		o.requires = ""
	}
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, pool: pool, dsn: dsn, bao: newBao(t), up: newUpstream(t), prov: newProvider(t), dir: t.TempDir(), key: fmt.Sprintf("run-%d", time.Now().UnixNano())}
	w.bao.set("agent_orchestrator", "ci/up", map[string]any{"value": upstreamToken})
	w.bao.set("agent_orchestrator", "ci/ro", map[string]any{"value": upstreamROToken})
	w.bao.set("agent_orchestrator", "ci/prov", map[string]any{"api_key": "provider-key-ABCDEF123456"})
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('up-cred','agent_orchestrator/ci/up','value'), ('prov-key','agent_orchestrator/ci/prov','api_key')`)
	x(`INSERT INTO ao.providers(name, wire, base_url, auth, secret_ref_id) SELECT 'fakeprov','openai',$1,'bearer', id FROM ao.secret_refs WHERE name='prov-key'`, w.prov.srv.URL)
	x(`INSERT INTO ao.provider_models(provider_id, model) SELECT id,'fake-model' FROM ao.providers WHERE name='fakeprov'`)
	req := "{}"
	if o.requires != "" {
		req = "{" + o.requires + "}"
	}
	x(`INSERT INTO ao.mcp_servers(name, transport, url, rw_secret_ref_id, ro_strategy, require_tools) SELECT 'site','http',$1, id, 'gateway_allowlist', $2::text[] FROM ao.secret_refs WHERE name='up-cred'`, w.up.srv.URL, req)
	x(`UPDATE ao.env_versions SET mcp_server_ids=(SELECT array_agg(id) FROM ao.mcp_servers WHERE name='site'), allow_dangerous=$1`, o.dangerous)
	x(`INSERT INTO ao.mcp_tools(server_id, name, class) SELECT id, v.n, v.c FROM ao.mcp_servers, (VALUES ('get_page','read'),('update_page','write'),('execute_php','dangerous')) v(n,c) WHERE name='site'`)
	if o.perms != nil {
		x(`UPDATE ao.agent_versions SET permissions=$1::jsonb`, *o.perms)
	} else {
		x(`UPDATE ao.agent_versions SET permissions=jsonb_set(permissions,'{fields,description}','"rw"')`)
	}
	var cardID int64
	if w.runID, cardID, err = dbtest.InsertRun(ctx, pool, w.key, o.mode, "fakeprov", 900); err != nil {
		t.Fatal(err)
	}
	x(`UPDATE ao.cards SET state='running', engine_node='n3' WHERE id=$1`, cardID) // the card is running the run, as the engine has it while a container lives
	return w
}

// serve starts the broker and opens the run's socket through the grant, as the launcher does.
func (w *world) serve() {
	w.t.Helper()
	g, err := BuildGrant(context.Background(), w.pool, w.key)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := RecordGrant(context.Background(), w.pool, g, w.dir); err != nil {
		w.t.Fatal(err)
	}
	w.b = &Broker{Pool: w.pool, Vault: w.bao.client(w.t, "rid-r", 0), Poll: 200 * time.Millisecond, ModelPrivateOK: !w.strictModel}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	go w.b.Run(ctx)
	w.t.Cleanup(cancel)
	w.waitSocket()
}

// restart ends the broker that serves the run and serves it again from the run row as it is now (a test that changes the run's agent or card after the first serve): the old broker's grant must not
// answer a call of the new one, so the first is stopped and its socket gone before the second is started.
func (w *world) restart() {
	w.t.Helper()
	w.cancel()
	for i := 0; i < 100; i++ {
		c, err := net.Dial("unix", w.sock())
		if err != nil {
			break
		}
		c.Close()
		time.Sleep(50 * time.Millisecond)
	}
	w.serve()
}

func (w *world) sock() string { return filepath.Join(w.dir, SocketName) }

func (w *world) waitSocket() {
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", w.sock()); err == nil {
			c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	w.t.Fatal("the broker never opened the socket")
}

func (w *world) httpc() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", w.sock())
	}}, Timeout: 20 * time.Second}
}

// raw posts a JSON-RPC body to /mcp/<server> exactly as an agent's shell could, and returns the HTTP status and the body.
func (w *world) raw(server, body string) (int, string) {
	req, _ := http.NewRequest("POST", "http://broker/mcp/"+server, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := w.httpc().Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b := make([]byte, 1<<16)
	n, _ := resp.Body.Read(b)
	return resp.StatusCode, string(b[:n])
}

// session connects an SDK client to /mcp/<server> over the run's socket.
func (w *world) session(server string) *mcp.ClientSession {
	w.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: "http://broker/mcp/" + server, HTTPClient: w.httpc(), DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		w.t.Fatalf("connect %s: %v", server, err)
	}
	w.t.Cleanup(func() { cs.Close() })
	return cs
}

func (w *world) q(sql string, a ...any) string {
	var s string
	if err := w.pool.QueryRow(context.Background(), `SELECT coalesce(`+sql+`::text,'')`, a...).Scan(&s); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (w *world) calls(tool, status string) string {
	return w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND tool=$2 AND status=$3)`, w.runID, tool, status)
}

func newGet(u string) (*http.Request, error) { return http.NewRequest("GET", u, nil) }
