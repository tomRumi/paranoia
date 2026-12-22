package broker

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (w *world) admin(t *testing.T, writer bool) (*http.Client, *Admin) {
	a := &Admin{B: w.b}
	if writer {
		a.Writer = w.bao.client(t, "rid-w", -1)
	}
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go a.Serve(ctx, sock)
	waitSock(sock)
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}, a
}

// waitSock blocks until the unix socket accepts a connection (Admin.Serve listens in a goroutine): every test that starts Serve waits with this, never by posting in a loop.
func waitSock(sock string) {
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func post(c *http.Client, path, body string) (int, string) {
	resp, err := c.Post("http://admin"+path, "application/json", strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The provider key is handed out for a starting run, once it is granted; not for an ended run, not after the deadline, not for an unknown run.
func TestRunEnvHandsTheKeyToALiveRunOnly(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	c, _ := w.admin(t, false)
	code, out := post(c, "/runenv/"+w.key, "")
	var env struct{ Env map[string]string }
	json.Unmarshal([]byte(out), &env)
	if code != 200 || env.Env["PROVIDER_API_KEY"] == "" || strings.Contains(out, "provider-key-ABCDEF123456") { // the run is given a placeholder (modelproxy_test.go)
		t.Fatalf("runenv: %d %s", code, out)
	}
	if h := w.q(`(SELECT count(*) FROM ao.history WHERE kind='secret' AND action='secret.used')`); h != "0" {
		t.Errorf("a hand-out is on record for a key that was not handed out: %s", h)
	}
	if strings.Contains(w.q(`(SELECT string_agg(summary,' ') FROM ao.history)`), "ABCDEF123456") {
		t.Error("the key value is in the journal")
	}
	if code, _ := post(c, "/runenv/no-such-run", ""); code != 404 {
		t.Errorf("unknown run: %d", code)
	}
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET status='ok' WHERE id=$1`, w.runID)
	if code, _ := post(c, "/runenv/"+w.key, ""); code != 403 {
		t.Errorf("an ended run got its key: %d", code)
	}
}

func TestTheAppCanWriteASecretButNeverReadOne(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	c, _ := w.admin(t, true)
	code, out := post(c, "/secrets/prov-key", `{"value":"brand-new-key-VALUE-777"}`)
	if code != 200 {
		t.Fatalf("write: %d %s", code, out)
	}
	if strings.Contains(out, "VALUE-777") {
		t.Fatal("the answer carries the value")
	}
	w.bao.mu.Lock()
	got := w.bao.data["agent_orchestrator/ci/prov"]["api_key"]
	ver := w.bao.ver["agent_orchestrator/ci/prov"]
	w.bao.mu.Unlock()
	if got != "brand-new-key-VALUE-777" || ver != 2 {
		t.Fatalf("vault holds %v version %d", got, ver)
	}
	if h := w.q(`(SELECT string_agg(summary,' ') FROM ao.history WHERE action='secret.written')`); !strings.Contains(h, "version 2") || strings.Contains(h, "VALUE-777") {
		t.Errorf("history: %q", h)
	}
	resp, _ := c.Get("http://admin/secrets/meta")
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(b), "VALUE-777") || strings.Contains(string(b), "ABCDEF") || !strings.Contains(string(b), "prov-key") {
		t.Errorf("meta: %s", b)
	}
	for _, p := range []string{"/secrets/..%2Fx", "/secrets/UPPER", "/secrets/no-such-name"} {
		if code, _ := post(c, p, `{"value":"x"}`); code == 200 {
			t.Errorf("%s was written", p)
		}
	}
	// without a writer role nothing is written
	c2, _ := w.admin(t, false)
	if code, _ := post(c2, "/secrets/prov-key", `{"value":"zzzzzzzz"}`); code == 200 {
		t.Error("a write without the writer role")
	}
}

// Finding 8: a secret write changes ONE field and keeps the rest of the entry, whatever the cache or the vault do in between.
func twoFieldSecret(t *testing.T) (*world, *http.Client) {
	t.Helper()
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	w.bao.set("projects", "demo/ssh", map[string]any{"private_key": "OLD-KEY", "known_hosts": "OLD-HOSTS"})
	w.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('ssh-key','projects/demo/ssh','private_key'), ('ssh-hosts','projects/demo/ssh','known_hosts')`)
	c, _ := w.admin(t, true)
	return w, c
}

func (w *world) entry(path string) map[string]any {
	w.bao.mu.Lock()
	defer w.bao.mu.Unlock()
	m := map[string]any{}
	for k, v := range w.bao.data[path] {
		m[k] = v
	}
	return m
}

// Cause: the merge read came from the broker's 60-second cache, so after one field was rotated the next write put the old value of the first one back.
func TestARotatedFieldIsNotRevertedByTheNextWrite(t *testing.T) {
	w, c := twoFieldSecret(t)
	w.b.Vault.Read(context.Background(), "projects", "demo/ssh", "private_key") // the broker has the entry cached, as it has after any run
	if code, out := post(c, "/secrets/ssh-key", `{"value":"NEW-KEY"}`); code != 200 {
		t.Fatalf("write 1: %d %s", code, out)
	}
	if code, out := post(c, "/secrets/ssh-hosts", `{"value":"NEW-HOSTS"}`); code != 200 {
		t.Fatalf("write 2: %d %s", code, out)
	}
	if e := w.entry("projects/demo/ssh"); e["private_key"] != "NEW-KEY" || e["known_hosts"] != "NEW-HOSTS" {
		t.Fatalf("the entry is %v: the second write reverted the first", e)
	}
	if v, _ := w.b.Vault.Read(context.Background(), "projects", "demo/ssh", "private_key"); v != "NEW-KEY" {
		t.Errorf("the broker still serves the rotated key as %q: a run would be handed the old one", v)
	}
}

// The broker holds a cached copy of the entry (as it does after any run); somebody else (the owner in the vault's UI) changes the other field behind its back. The write must start
// from what the vault holds now, not from the copy.
func TestAStaleCachedCopyNeverDecidesAWrite(t *testing.T) {
	w, c := twoFieldSecret(t)
	w.b.Vault.Read(context.Background(), "projects", "demo/ssh", "private_key") // cached: OLD-KEY, OLD-HOSTS
	w.bao.set("projects", "demo/ssh", map[string]any{"private_key": "OLD-KEY", "known_hosts": "CHANGED-IN-THE-UI"})
	if code, out := post(c, "/secrets/ssh-key", `{"value":"NEW-KEY"}`); code != 200 {
		t.Fatalf("write: %d %s", code, out)
	}
	if e := w.entry("projects/demo/ssh"); e["private_key"] != "NEW-KEY" || e["known_hosts"] != "CHANGED-IN-THE-UI" {
		t.Fatalf("the entry is %v: the write started from a stale copy", e)
	}
}

// Cause: a read that failed was treated as "the entry is empty", and the write that followed replaced the entry with the one field.
func TestAFailedReadWritesNothing(t *testing.T) {
	w, c := twoFieldSecret(t)
	w.bao.mu.Lock()
	w.bao.failReads = true
	w.bao.mu.Unlock()
	if code, _ := post(c, "/secrets/ssh-key", `{"value":"NEW-KEY"}`); code == 200 {
		t.Fatal("a write went through although the entry could not be read first")
	}
	if e := w.entry("projects/demo/ssh"); e["private_key"] != "OLD-KEY" || e["known_hosts"] != "OLD-HOSTS" {
		t.Fatalf("the entry is %v after a refused write", e)
	}
}

// Another writer gets in between the read and the write: the write finds the version changed (check-and-set), reads again and merges; the other writer's field survives.
func TestAChangeBetweenReadAndWriteIsMergedNotOverwritten(t *testing.T) {
	w, c := twoFieldSecret(t)
	w.bao.mu.Lock()
	w.bao.beforePost = func(b *bao, key string) {
		b.data[key] = map[string]any{"private_key": "OLD-KEY", "known_hosts": "ROTATED-BY-SOMEONE-ELSE"}
		b.ver[key]++
	}
	w.bao.mu.Unlock()
	if code, out := post(c, "/secrets/ssh-key", `{"value":"NEW-KEY"}`); code != 200 {
		t.Fatalf("write: %d %s", code, out)
	}
	if e := w.entry("projects/demo/ssh"); e["private_key"] != "NEW-KEY" || e["known_hosts"] != "ROTATED-BY-SOMEONE-ELSE" {
		t.Fatalf("the entry is %v: the other writer's change was overwritten", e)
	}
}

// Finding 2 of the slice-3 review: an agent that prints its environment put the provider key in its transcript, and the transcript was served as it was. The app holds no key after a start, so
// it asks the broker to take the run's own values out of a text. This works for a run that is over (that is when a transcript is read), says nothing about the value, and fails closed.
func TestRedactTakesTheRunsOwnKeyOutOfAnyText(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	envWithLogin(t, w) // the values a run holds are its tool credentials; the model key stays with the broker
	w.serve()
	c, _ := w.admin(t, false)
	text := "env says PROVIDER_API_KEY=" + toolPass + " and {\"k\":\"" + toolPass + "\"}"
	code, out := post(c, "/redact/"+w.key, text)
	if code != 200 || strings.Contains(out, toolPass) || !strings.Contains(out, "PROVIDER_API_KEY=[redacted]") {
		t.Fatalf("redact: %d %s", code, out)
	}
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET status='ok' WHERE id=$1`, w.runID)
	if code, out := post(c, "/redact/"+w.key, text); code != 200 || strings.Contains(out, toolPass) {
		t.Errorf("a run that is over: %d %s", code, out)
	}
	if code, _ := post(c, "/redact/no-such-run", text); code != 404 {
		t.Errorf("unknown run: %d", code)
	}
	if strings.Contains(w.q(`(SELECT coalesce(string_agg(summary,' '),'') FROM ao.history)`), toolPass) {
		t.Error("the key value is in the journal")
	}
	w.bao.mu.Lock()
	w.bao.failReads = true
	w.bao.mu.Unlock()
	w.b.Vault.Forget("projects", "demo/browser-admin")
	if code, out := post(c, "/redact/"+w.key, text); code == 200 || strings.Contains(out, toolPass) {
		t.Errorf("a vault that does not answer must withhold the text, not return it as it is: %d %s", code, out)
	}
}

// The Credentials page's Remove (design v3 M3 Q3): the broker destroys the entry of the named row, every field and version, with the writer role; never one Paranoia manages, never
// without the writer, never a name that is not declared. The value is never read or answered.
func TestDestroyASecretsEntryButNeverAManagedOne(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	w.bao.set("projects", "demo/login", map[string]any{"username": "u", "password": "SECRET-PW-123"})
	w.bao.set("agent_orchestrator", "services/deputy-tools", map[string]any{"token": "t"})
	w.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('projects/demo/login/username','projects/demo/login','username'), ('projects/demo/login/password','projects/demo/login','password'), ('deputy-tools-token','agent_orchestrator/services/deputy-tools','token') ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING`)
	c0, _ := w.admin(t, false)
	if code, _ := post(c0, "/secret-destroy/projects/demo/login/password", `{"by":0}`); code == 200 {
		t.Fatal("destroyed without the writer role")
	}
	c, _ := w.admin(t, true)
	if code, _ := post(c, "/secret-destroy/deputy-tools-token", `{}`); code != 403 || w.entry("agent_orchestrator/services/deputy-tools")["token"] != "t" {
		t.Fatalf("a managed entry: %d", code)
	}
	if code, _ := post(c, "/secret-destroy/no-such-name", `{}`); code != 404 {
		t.Errorf("an undeclared name: %d", code)
	}
	code, out := post(c, "/secret-destroy/projects/demo/login/password", `{}`)
	if code != 200 || strings.Contains(out, "SECRET-PW") || !strings.Contains(out, "projects/demo/login") {
		t.Fatalf("destroy: %d %s", code, out)
	}
	if len(w.entry("projects/demo/login")) != 0 {
		t.Fatal("the entry is still in the vault")
	}
}
