package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

const ntfyCanary = "tk_ntfy-CANARY-7f3a9c1e5b"

type ntfyWorld struct {
	db    *pgxpool.Pool
	adm   *Admin
	c     AdminClient
	logs  *bytes.Buffer
	mu    sync.Mutex
	got   []map[string]any
	auth  []string
	reply atomic.Int32 // the fake ntfy's status; 0 = 200
	srv   *httptest.Server
	bao   *bao
}

// newNtfyBare: no database. A fake ntfy at http://127.0.0.1 (loopback: allowed), the token in the fake vault, the admin socket served, and the address and topic already in the
// broker's cache (as the warm-up at start leaves them): what the push itself does, runnable without Postgres.
func newNtfyBare(t *testing.T) *ntfyWorld {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &ntfyWorld{logs: &bytes.Buffer{}}
	log.SetOutput(w.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.auth = append(w.auth, r.Header.Get("Authorization"))
		if c := w.reply.Load(); c != 0 { // a hostile or broken server: the token comes back in its error
			http.Error(rw, "refused: "+r.Header.Get("Authorization"), int(c))
			return
		}
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		w.got = append(w.got, m)
		rw.Write([]byte(`{"id":"x"}`))
	}))
	t.Cleanup(w.srv.Close)
	w.bao = newBao(t)
	w.bao.set("agent_orchestrator", "services/ntfy", map[string]any{"token": ntfyCanary})
	w.adm = &Admin{B: &Broker{Vault: w.bao.client(t, "rid-r", -1), Log: log.New(w.logs, "broker: ", 0)}, Ntfy: &Ntfy{}}
	w.adm.Ntfy.put(ntfyConf{url: w.srv.URL, topic: "factory-owner", owner: 2})
	dir, _ := os.MkdirTemp("", "nt")
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "broker.sock")
	go w.adm.Serve(ctx, sock)
	waitSock(sock)
	w.c = AdminClient{Sock: sock}
	return w
}

// newNtfyWorld: newNtfyBare over a database with two owners (the first with no topic, the second with topic factory-owner) and the fake ntfy set as ntfy_url. The broker reads them
// as the database role ao_broker (SET ROLE on each connection), so the grant in migrations/0250_alerts.sql is what these tests run on; w.db is the owner's connection for setup.
func newNtfyWorld(t *testing.T) *ntfyWorld {
	t.Helper()
	dsn := dbtest.New(t)
	w := newNtfyBare(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w.db = pool
	for _, q := range []string{
		`INSERT INTO ao.actors(kind,name) VALUES ('system','system'), ('user','first'), ('user','second')`,
		`INSERT INTO ao.users(id, login, display_name, role, password_hash) SELECT id, name, name, 'owner', 'x' FROM ao.actors WHERE kind='user'`,
		`UPDATE ao.users SET ntfy_topic='factory-owner' WHERE login='second'`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_broker`); return err }
	bp, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bp.Close)
	w.adm.Ntfy = &Ntfy{DB: bp}
	w.setURL(t, w.srv.URL)
	return w
}

func (w *ntfyWorld) setURL(t *testing.T, u string) {
	t.Helper()
	if _, err := w.db.Exec(context.Background(), `INSERT INTO ao.settings(key,value) VALUES ('ntfy_url', to_jsonb($1::text)) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, u); err != nil {
		t.Fatal(err)
	}
	if w.adm != nil {
		w.adm.Ntfy.forget() // the next call reads again
	}
}

func (w *ntfyWorld) sent() int { w.mu.Lock(); defer w.mu.Unlock(); return len(w.got) }

func (w *ntfyWorld) status(t *testing.T) NotifyStatus {
	t.Helper()
	st, err := w.c.NotifyStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// POST /notify takes only title, text and priority: the broker resolves the server (the owner's setting), the owner's topic and the token (vault) itself. The token is in no
// reply and no log line, not even when ntfy echoes it back; GET /notify reports the last push as observed.
func TestNotifyResolvesServerTopicAndTokenItself(t *testing.T) {
	w := newNtfyWorld(t)
	ctx := context.Background()
	if st := w.status(t); !st.Configured || st.Topic != "factory-owner" || st.LastOK != nil || st.LastFail != nil {
		t.Fatalf("status before a push: %+v", st)
	}
	if err := w.c.Notify(ctx, "Factory alert: engine", "The engine has not ticked for 75 s.", 4); err != nil {
		t.Fatal(err)
	}
	if len(w.got) != 1 || w.got[0]["topic"] != "factory-owner" || w.got[0]["title"] != "Factory alert: engine" || w.got[0]["message"] != "The engine has not ticked for 75 s." || w.got[0]["priority"] != 4.0 {
		t.Fatalf("ntfy got %v", w.got)
	}
	if w.auth[0] != "Bearer "+ntfyCanary {
		t.Fatalf("ntfy was not given the broker's token: %q", w.auth[0])
	}
	if st := w.status(t); st.LastOK == nil || st.LastFail != nil {
		t.Errorf("status after a push: %+v", st)
	}
	var errs []string
	// ntfy refuses (4xx, echoing the token): a permanent refusal, in words, without the token; the status shows it
	w.reply.Store(401)
	err := w.c.Notify(ctx, "t", "x", 3)
	var ae *AdminError
	if !errors.As(err, &ae) || !ae.Permanent() || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("a 4xx from ntfy: %v", err)
	}
	errs = append(errs, err.Error())
	st := w.status(t)
	if st.LastFail == nil || !strings.Contains(st.LastError, "HTTP 401") {
		t.Errorf("status after a refusal: %+v", st)
	}
	errs = append(errs, st.LastError)
	// a 5xx: may pass later
	w.reply.Store(503)
	if err := w.c.Notify(ctx, "t", "x", 3); !errors.As(err, &ae) || ae.Permanent() {
		t.Errorf("a 5xx from ntfy reads as permanent: %v", err)
	}
	w.reply.Store(0)
	for _, s := range append(errs, w.logs.String()) {
		if strings.Contains(s, ntfyCanary) || strings.Contains(s, "CANARY") {
			t.Fatalf("the ntfy token leaked: %q", s)
		}
	}
	// the address and topic outlive a database outage (the watchdog pushes when the app and its database are gone)
	w.adm.Ntfy.mu.Lock()
	w.adm.Ntfy.confAt = time.Now().Add(-time.Hour)
	w.adm.Ntfy.mu.Unlock()
	w.adm.Ntfy.DB.Close()
	if err := w.c.Notify(ctx, "Factory down", "The factory app does not answer.", 5); err != nil || w.got[len(w.got)-1]["topic"] != "factory-owner" {
		t.Errorf("with the database down: %v", err)
	}
}

// Not configured, each in words, on POST (503, may pass once set) and on GET: no address, an http address off this machine, no topic, an empty token.
func TestNotifyNotConfiguredSaysWhatIsMissing(t *testing.T) {
	w := newNtfyWorld(t)
	ctx := context.Background()
	check := func(want string) {
		t.Helper()
		w.adm.Ntfy.forget()
		st := w.status(t)
		if st.Configured || !strings.Contains(st.Missing, want) {
			t.Errorf("status: %+v, want missing %q", st, want)
		}
		err := w.c.Notify(ctx, "t", "x", 3)
		var ae *AdminError
		if !errors.As(err, &ae) || ae.Status != 503 || ae.Permanent() || !strings.Contains(err.Error(), want) {
			t.Errorf("notify: %v, want 503 with %q", err, want)
		}
	}
	w.setURL(t, "")
	check("no ntfy server address")
	w.setURL(t, "http://ntfy.example.org")
	check("must be https")
	w.setURL(t, w.srv.URL)
	w.db.Exec(ctx, `UPDATE ao.users SET ntfy_topic=NULL`)
	check("no owner has set an ntfy topic")
	w.db.Exec(ctx, `UPDATE ao.users SET ntfy_topic='factory-owner'`)
	w.bao.set("agent_orchestrator", "services/ntfy", map[string]any{"token": ""})
	check("token in the vault is empty")
	if w.sent() != 0 {
		t.Errorf("sent while not configured: %d", w.sent())
	}
	w.adm.Ntfy = nil
	if st := w.status(t); st.Configured || !strings.Contains(st.Missing, "does not send phone alerts") {
		t.Errorf("no Ntfy: %+v", st)
	}
}

// Title and text are clipped to ntfy's limit; past RateMax delivered in the window the phone gets one "more alerts" notice and then nothing. Over the limit is a 429 the caller
// tries again later (not a refusal: the window frees). Only delivered messages count: pushes that failed first do not use up the window.
func TestNotifyClipsAndRateLimits(t *testing.T) {
	w := newNtfyBare(t)
	ctx := context.Background()
	if err := w.c.Notify(ctx, strings.Repeat("t", 5000), strings.Repeat("é", 3000), 3); err != nil {
		t.Fatal(err)
	}
	m := w.got[0]["message"].(string)
	if len(m) > MaxBytes || !strings.HasSuffix(m, "…") || len(w.got[0]["title"].(string)) > MaxBytes || !strings.HasPrefix(m, "éé") {
		t.Fatalf("not clipped: message %d bytes, title %d", len(m), len(w.got[0]["title"].(string)))
	}
	w.reply.Store(503) // ntfy fails 10 times: none of them counts
	for i := 0; i < 10; i++ {
		w.c.Notify(ctx, "t", "x", 3)
	}
	w.reply.Store(0)
	for i := 1; i < RateMax; i++ {
		if err := w.c.Notify(ctx, "t", "x", 3); err != nil {
			t.Fatal(i, err)
		}
	}
	var ae *AdminError
	for i := 0; i < 3; i++ {
		if err := w.c.Notify(ctx, "t", "over", 3); !errors.As(err, &ae) || ae.Status != 429 || ae.Permanent() {
			t.Fatalf("over the limit: %v (want a 429 that is tried again)", err)
		}
	}
	if w.sent() != RateMax+1 || w.got[RateMax]["title"] != "Factory: more alerts" || !strings.Contains(w.got[RateMax]["message"].(string), "see the Health page") {
		t.Fatalf("after the limit: %d sent, last %v", w.sent(), w.got[w.sent()-1])
	}
}

// An ntfy outage longer than the rate limit: every try fails and may be tried again (a 5xx, a 429 or a 408 from ntfy, or no answer at all), none uses up the window, and once
// ntfy is back the alerts are delivered. Only a real refusal (400, 401, 403, 413) is final.
func TestNotifyOutageThenBackDelivers(t *testing.T) {
	w := newNtfyBare(t)
	ctx := context.Background()
	var ae *AdminError
	for i, code := range []int32{503, 429, 408, 500, 502} {
		w.reply.Store(code)
		for j := 0; j < 8; j++ { // 40 tries in all, more than RateMax
			if err := w.c.Notify(ctx, "Factory alert", "x", 4); !errors.As(err, &ae) || ae.Permanent() {
				t.Fatalf("ntfy %d (try %d): %v, want an error tried again", code, i*8+j, err)
			}
		}
	}
	url := w.srv.URL
	w.adm.Ntfy.put(ntfyConf{url: "http://127.0.0.1:1", topic: "factory-owner"}) // nothing listens: no answer
	if err := w.c.Notify(ctx, "t", "x", 4); !errors.As(err, &ae) || ae.Permanent() {
		t.Fatalf("ntfy not answering: %v", err)
	}
	w.adm.Ntfy.put(ntfyConf{url: url, topic: "factory-owner"})
	w.reply.Store(0)
	for i := 0; i < RateMax; i++ {
		if err := w.c.Notify(ctx, "Factory alert", "delivered", 4); err != nil {
			t.Fatalf("ntfy back, alert %d: %v", i, err)
		}
	}
	if w.sent() != RateMax {
		t.Fatalf("delivered after the outage: %d, want %d", w.sent(), RateMax)
	}
	for _, code := range []int32{400, 401, 403, 413} {
		w.reply.Store(code)
		if err := w.c.Notify(ctx, "t", "x", 4); !errors.As(err, &ae) || !ae.Permanent() {
			t.Errorf("ntfy %d: %v, want a final refusal", code, err)
		}
	}
}

// What the app's notifier gives up on: a refusal of the request itself. A rate limit (429), a timeout (408), a 5xx and no answer may pass later.
func TestAdminErrorPermanent(t *testing.T) {
	for code, perm := range map[int]bool{400: true, 401: true, 403: true, 404: true, 413: true, 422: true, 408: false, 429: false, 500: false, 502: false, 503: false} {
		if got := (&AdminError{Status: code}).Permanent(); got != perm {
			t.Errorf("HTTP %d: permanent %v, want %v", code, got, perm)
		}
	}
}

// The address and topic are read at start (Keep) and kept fresh, so a database that goes down before the first push does not stop it (the watchdog pushes when the app and
// its database are gone).
func TestNotifyWarmsItsCacheAtStart(t *testing.T) {
	w := newNtfyWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.adm.Ntfy.forget()
	go w.adm.Ntfy.Keep(ctx)
	for i := 0; i < 100 && !w.adm.Ntfy.loaded(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	w.adm.Ntfy.DB.Close()
	if err := w.c.Notify(ctx, "Factory down", "The factory app does not answer.", 5); err != nil || w.sent() != 1 || w.got[0]["topic"] != "factory-owner" {
		t.Fatalf("first push with the database gone: %v, sent %d", err, w.sent())
	}
}

// The status carries a signature of the push configuration (server, topic, token: an HMAC, never the token): it changes when any of them does, so the app can try a given-up
// alert again.
func TestNotifyStatusConfigChangesWithTheToken(t *testing.T) {
	w := newNtfyBare(t)
	a := w.status(t).Config
	if a == "" || strings.Contains(a, ntfyCanary) {
		t.Fatalf("config signature %q", a)
	}
	if b := w.status(t).Config; b != a {
		t.Fatalf("signature not stable: %q %q", a, b)
	}
	w.bao.set("agent_orchestrator", "services/ntfy", map[string]any{"token": ntfyCanary + "2"})
	if b := w.status(t).Config; b == a || b == "" {
		t.Fatalf("token changed, signature %q -> %q", a, b)
	}
	w.adm.Ntfy.put(ntfyConf{url: w.srv.URL, topic: "other-topic"})
	if c := w.status(t).Config; c == a {
		t.Fatalf("topic changed, signature unchanged")
	}
}

func TestNtfyURLProblem(t *testing.T) {
	for u, ok := range map[string]bool{"https://ntfy.sh": true, "https://ntfy.example/x": true, "http://127.0.0.1:8080": true, "http://localhost": true, "http://[::1]:80": true,
		"http://ntfy.sh": false, "http://10.0.0.1": false, "": false, "ftp://x": false, "ntfy.sh": false} {
		if got := NtfyURLProblem(u) == ""; got != ok {
			t.Errorf("%q: allowed %v, want %v (%s)", u, got, ok, NtfyURLProblem(u))
		}
	}
}
