package memory

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/secrets"
)

// These tests run against a REAL hms, started here from its binary with a home and a token directory of its own (so a test can put a bad file in the directory without touching anyone
// else's instance); only the vault is a stand-in. Vectors are off (HMS_VECTORS=0): what is tested is tenancy and status, which do not depend on the embedder. They are skipped when no
// binary is given, unless AO_REQUIRE_MEMORY=1 (the item sets it), which makes a missing binary a failure and not a silent pass.
//   AO_TEST_HMS_BIN   the hms binary, built from its source at the pin (go build ./cmd/harness-memory)

type bao struct {
	mu   sync.Mutex
	data map[string]map[string]any
	ver  map[string]int
}

func newBao(t *testing.T) (*secrets.Client, *secrets.Client, *bao) {
	b := &bao{data: map[string]map[string]any{}, ver: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(srv.Close)
	d := t.TempDir()
	r := secrets.Role{RoleIDFile: filepath.Join(d, "rid"), SecretIDFile: filepath.Join(d, "sid")}
	os.WriteFile(r.RoleIDFile, []byte("r\n"), 0o600)
	os.WriteFile(r.SecretIDFile, []byte("s\n"), 0o600)
	return &secrets.Client{Addr: srv.URL, Role: r, CacheTTL: -1}, &secrets.Client{Addr: srv.URL, Role: r, CacheTTL: -1}, b
}

func (b *bao) serve(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/v1/")
	if p == "auth/approle/login" {
		json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "t", "lease_duration": 3600}})
		return
	}
	parts := strings.SplitN(p, "/", 3)
	key := parts[0] + "/" + parts[2]
	switch {
	case parts[1] == "data" && r.Method == "GET":
		d, ok := b.data[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": d, "metadata": map[string]any{"version": b.ver[key]}}})
	case parts[1] == "data" && r.Method == "POST":
		var in struct {
			Data    map[string]any
			Options struct{ Cas *int }
		}
		json.NewDecoder(r.Body).Decode(&in)
		if in.Options.Cas != nil && *in.Options.Cas != b.ver[key] {
			http.Error(w, `{"errors":["check-and-set parameter did not match"]}`, 400)
			return
		}
		b.data[key] = in.Data
		b.ver[key]++
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"version": b.ver[key]}})
	default:
		http.NotFound(w, r)
	}
}

type hmsInstance struct {
	cl  *Client
	dir string // its token directory
}

func realHMS(t *testing.T) hmsInstance {
	bin := os.Getenv("AO_TEST_HMS_BIN")
	if bin == "" {
		if os.Getenv("AO_REQUIRE_MEMORY") == "1" {
			t.Fatal("AO_REQUIRE_MEMORY=1 and no hms binary is given (AO_TEST_HMS_BIN)")
		}
		t.Skip("no hms binary (AO_TEST_HMS_BIN)")
	}
	home := t.TempDir()
	dir := filepath.Join(home, "tokens")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "HMS_HOME="+home, "HMS_VECTORS=0", "HMS_REPO=", "HMS_DB=")
	if out, err := (&exec.Cmd{Path: bin, Args: []string{bin, "init", "--yes"}, Env: env}).CombinedOutput(); err != nil {
		t.Fatalf("hms init: %v: %s", err, out)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	logf, _ := os.Create(filepath.Join(home, "serve.log"))
	cmd := &exec.Cmd{Path: bin, Args: []string{bin, "serve", "-addr", addr}, Env: append(env, "HMS_TOKENS_DIR="+dir), Stdout: logf, Stderr: logf}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Signal(os.Interrupt); cmd.Wait(); logf.Close() })
	for i := 0; ; i++ {
		if r, err := http.Get("http://" + addr + "/healthz"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				break
			}
		}
		if i == 100 {
			b, _ := os.ReadFile(filepath.Join(home, "serve.log"))
			t.Fatalf("hms did not answer /healthz on %s: %s", addr, b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return hmsInstance{&Client{URL: "http://" + addr + "/mcp"}, dir}
}

func vaultToken(t *testing.T, r *secrets.Client, ns, field string) string {
	v, err := r.Read(context.Background(), "agent_orchestrator", "memory/"+ns, field)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func listed(t *testing.T, cl *Client, token, ns, status string) Listing {
	t.Helper()
	l, err := cl.List(context.Background(), token, ns, status)
	if err != nil {
		t.Fatalf("list %s %s: %v", ns, status, err)
	}
	return l
}

// The fence is hms's: a token of one project can do nothing in another, a staged token's note waits for the owner and says who wrote it, and a staged token cannot touch what the owner
// checked. The provisioning is ours: the file it writes is the one hms reads (the old memory-rag form is refused), and running it again changes nothing.
func TestProjectsOnARealHMS(t *testing.T) {
	h := realHMS(t)
	cl := h.cl
	rd, wr, _ := newBao(t)
	p := &Provisioner{Reader: rd, Writer: wr, Mount: "agent_orchestrator", Dir: h.dir}
	ctx := context.Background()
	a, b := "ao-p-alpha", "ao-p-beta"

	made, err := p.Ensure(ctx, a, TokensOf("project", "engineer", "reviewer"))
	if err != nil || len(made) != 3 {
		t.Fatalf("first Ensure: made %v, err %v", made, err)
	}
	if made, err = p.Ensure(ctx, a, TokensOf("project", "engineer", "reviewer")); err != nil || len(made) != 0 {
		t.Fatalf("a complete namespace changes nothing: made %v, err %v", made, err)
	}
	if _, err := p.Ensure(ctx, b, TokensOf("project", "engineer")); err != nil {
		t.Fatal(err)
	}
	engA, revA, adminA := vaultToken(t, rd, a, RunField("engineer")), vaultToken(t, rd, a, RunField("reviewer")), vaultToken(t, rd, a, string(Admin))
	engB, adminB := vaultToken(t, rd, b, RunField("engineer")), vaultToken(t, rd, b, string(Admin))
	if engA == engB || engA == revA {
		t.Fatal("each agent has its own token in each project")
	}
	raw, _ := os.ReadFile(filepath.Join(h.dir, a+".json"))
	if strings.Contains(string(raw), engA) || strings.Contains(string(raw), adminA) {
		t.Fatal("the token file holds a token value, not a digest")
	}
	if fi, _ := os.Stat(filepath.Join(h.dir, a+".json")); fi.Mode().Perm() != 0o640 {
		t.Errorf("token file mode %04o, want 0640", fi.Mode().Perm())
	}

	// a staged learn waits for the owner, says who wrote it, and is marked in recall
	const text = "page/x: the footer quote is chosen when the page is built"
	if _, err := cl.Call(ctx, engA, "learn", map[string]any{"text": text, "project": a}); err != nil {
		t.Fatal(err)
	}
	l := listed(t, cl, adminA, a, "unverified")
	if l.Total != 1 || l.Notes[0].Author != "engineer" || l.Notes[0].Status != "unverified" {
		t.Fatalf("staged note: %+v", l)
	}
	note := l.Notes[0].Short
	if out, _ := cl.Call(ctx, revA, "recall", map[string]any{"query": "footer quote", "project": a, "layer": "memory"}); !strings.Contains(out, "unverified, by engineer") {
		t.Errorf("recall must mark the staged note with its author: %q", out)
	}

	// project B's tokens can do nothing in A
	for _, tok := range []string{engB, adminB} {
		for _, c := range []struct {
			tool string
			args map[string]any
		}{
			{"recall", map[string]any{"query": "footer quote", "project": a}},
			{"learn", map[string]any{"text": "z: written from b", "project": a}},
			{"retire", map[string]any{"id": note, "project": a}},
			{"verify", map[string]any{"id": note, "project": a}},
			{"list_memory", map[string]any{"project": a}},
		} {
			if out, err := cl.Call(ctx, tok, c.tool, c.args); err == nil {
				t.Errorf("a token of %s may %s in %s: %q", b, c.tool, a, out)
			}
		}
		cl.Call(ctx, tok, "retire", map[string]any{"id": note}) // its own project: the id is not there
		if out, _ := cl.Call(ctx, tok, "recall", map[string]any{"query": "footer quote", "layer": "memory"}); strings.Contains(out, "chosen when the page is built") {
			t.Errorf("a token of %s recalled a note of %s: %q", b, a, out)
		}
	}
	// D16: the gateway no longer forces `project`, so this is the whole fence: a token that names another project, a wildcard or the shared space is refused, and one that names none (the
	// agent's usual call) is its own project (hms internal/server/server.go:420 scope, internal/access/access.go:156 Resolve)
	for _, other := range []string{a, "*", "global", Shared} {
		if out, err := cl.Call(ctx, engB, "learn", map[string]any{"text": "z: from b, naming " + other, "project": other}); err == nil {
			t.Errorf("a token of %s learned with project %q: %q", b, other, out)
		}
	}
	if _, err := cl.Call(ctx, engB, "learn", map[string]any{"text": "own: written by B with no project named"}); err != nil {
		t.Errorf("a token of %s could not learn without naming its project: %v", b, err)
	}
	if lb := listed(t, cl, adminB, b, "unverified"); lb.Total != 1 || !strings.Contains(lb.Notes[0].Text, "no project named") {
		t.Errorf("B's staged notes after one call without a project and four refused ones: %+v", lb)
	}
	if l = listed(t, cl, adminA, a, ""); l.Total != 1 || l.Notes[0].Status != "unverified" {
		t.Fatalf("after B's attempts A holds %+v", l)
	}

	// only the owner verifies; then the mark is gone
	if _, err := cl.Call(ctx, revA, "verify", map[string]any{"id": note, "project": a}); err == nil {
		t.Error("a run's token must not verify")
	}
	if _, err := cl.Call(ctx, adminA, "verify", map[string]any{"id": note, "project": a}); err != nil {
		t.Fatal(err)
	}
	if l = listed(t, cl, adminA, a, "active"); l.Total != 1 || l.Notes[0].Author != "engineer" {
		t.Fatalf("verified note: %+v", l)
	}
	if out, _ := cl.Call(ctx, engA, "recall", map[string]any{"query": "footer quote", "project": a, "layer": "memory"}); !strings.Contains(out, "chosen when the page is built") || strings.Contains(out, "unverified") {
		t.Errorf("the verified note is recalled without the mark: %q", out)
	}

	// a staged token cannot replace or take away the checked note; its own unverified note it may replace
	cl.Call(ctx, revA, "learn", map[string]any{"text": "page/x: the footer quote is random", "project": a, "supersedes": note})
	cl.Call(ctx, revA, "retire", map[string]any{"id": note, "project": a})
	if l = listed(t, cl, adminA, a, "active"); l.Total != 1 || l.Notes[0].Short != note {
		t.Fatalf("the verified note must still be listed: %+v", l)
	}
	if l = listed(t, cl, adminA, a, "unverified"); l.Total != 1 || l.Notes[0].Author != "reviewer" {
		t.Fatalf("the reviewer's claim waits, by the reviewer: %+v", l)
	}

	// the shared namespace: the read token recalls and cannot learn
	if _, err := p.Ensure(ctx, Shared, TokensOf("shared")); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Call(ctx, vaultToken(t, rd, Shared, string(Read)), "learn", map[string]any{"text": "z: nope", "project": Shared}); err == nil {
		t.Error("a read-only token must not learn")
	}

	// an agent taken off the project: its token leaves the file and stops working there
	if _, err := p.Ensure(ctx, a, TokensOf("project", "engineer")); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Call(ctx, revA, "recall", map[string]any{"query": "x", "project": a}); err == nil {
		t.Error("a token no longer in the file must not work")
	}
	if _, err := cl.Call(ctx, engA, "recall", map[string]any{"query": "x", "project": a}); err != nil {
		t.Errorf("the engineer's token still works: %v", err)
	}

	// the seed: as the owner, twice, the same count above zero
	seeds := []string{"site: the host is public", "plugin: x is off"}
	call := func(tool string, args map[string]any) (string, error) { return cl.Call(ctx, adminB, tool, args) }
	n1, err := Seed(call, b, seeds)
	if err != nil || n1 != 2 {
		t.Fatalf("seed: %d %v", n1, err)
	}
	if n2, err := Seed(call, b, seeds); err != nil || n2 != n1 {
		t.Fatalf("seed again: %d (first %d) %v", n2, n1, err)
	}
	if l = listed(t, cl, adminB, b, "active"); l.Notes[0].Author != Owner {
		t.Errorf("a seed note's author is the owner: %+v", l.Notes[0])
	}

	// the file form: memory-rag's `namespace` key is refused by hms, which then refuses every call that carries a token, until the file is gone
	old := filepath.Join(h.dir, "ao-p-old.json")
	ob, _ := json.Marshal(map[string]any{"version": 1, "namespace": "ao-p-old", "tokens": map[string]Rights{digest("x"): {}}})
	os.WriteFile(old, ob, 0o640)
	if _, err := cl.Call(ctx, engA, "recall", map[string]any{"query": "x", "project": a}); err == nil {
		t.Error("hms accepted a token file in the old form")
	}
	os.Remove(old)
	if _, err := cl.Call(ctx, engA, "recall", map[string]any{"query": "x", "project": a}); err != nil {
		t.Errorf("without the old file calls work again: %v", err)
	}
}

// hms keeps a note per text and never replaces one by its entity, so a seed line that is edited would leave its old text active beside the new one and agents would be told both. Seed
// retires the seed notes whose text left the seed files; what a run learned (even if it calls its note a seed:fact) is never touched.
func TestAnEditedSeedLineRetiresItsOldNote(t *testing.T) {
	h := realHMS(t)
	cl := h.cl
	rd, wr, _ := newBao(t)
	p := &Provisioner{Reader: rd, Writer: wr, Mount: "agent_orchestrator", Dir: h.dir}
	ctx := context.Background()
	const ns = "ao-p-gamma"
	if _, err := p.Ensure(ctx, ns, TokensOf("project", "engineer")); err != nil {
		t.Fatal(err)
	}
	admin, eng := vaultToken(t, rd, ns, string(Admin)), vaultToken(t, rd, ns, RunField("engineer"))
	call := func(tool string, args map[string]any) (string, error) { return cl.Call(ctx, admin, tool, args) }
	const keep, old, edited = "site: the host is public", "memory: a project holds a cap of 50 notes", "memory: a project's notes have no cap"
	if _, err := Seed(call, ns, []string{keep, old}); err != nil {
		t.Fatal(err)
	}
	const runNote, runSeedKind = "page/y: the menu is built by a theme hook", "page/z: an agent may call its note a seed:fact"
	for _, x := range []map[string]any{{"text": runNote, "project": ns}, {"text": runSeedKind, "kind": SeedKind, "project": ns}} {
		if _, err := cl.Call(ctx, eng, "learn", x); err != nil {
			t.Fatal(err)
		}
	}
	l := listed(t, cl, admin, ns, "unverified")
	if l.Total != 2 {
		t.Fatalf("the run's notes wait: %+v", l)
	}
	for _, x := range l.Notes { // verified by the owner, so they sit among the active notes the seed looks at
		if _, err := cl.Call(ctx, admin, "verify", map[string]any{"id": x.Short, "project": ns}); err != nil {
			t.Fatal(err)
		}
	}

	n, err := Seed(call, ns, []string{keep, edited})
	if err != nil {
		t.Fatal(err)
	}
	texts := func(status string) map[string]string {
		m := map[string]string{}
		for _, x := range listed(t, cl, admin, ns, status).Notes {
			m[x.Text] = x.Author
		}
		return m
	}
	act := texts("active")
	if _, ok := act[old]; ok {
		t.Errorf("the seed line that was edited is still active: %v", act)
	}
	if act[edited] != Owner || act[keep] != Owner {
		t.Errorf("the seed's current lines are active, by the owner: %v", act)
	}
	if act[runNote] != "engineer" || act[runSeedKind] != "engineer" {
		t.Errorf("a run's note, even one of kind seed:fact, is never retired by the seed: %v", act)
	}
	if n != len(act) || n != 4 {
		t.Errorf("Seed reports %d active notes, the namespace lists %d: %v", n, len(act), act)
	}
	if n2, err := Seed(call, ns, []string{keep, edited}); err != nil || n2 != n {
		t.Errorf("seeding the same files again changes nothing: %d (was %d) %v", n2, n, err)
	}
}
