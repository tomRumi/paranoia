package broker

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store/dbtest"
)

// provisioner adapts memory.Provisioner to provision.Admin for a test: the broker's admin call (memoryTokens, then Ensure), in process.
type provisioner struct {
	p *memory.Provisioner
	q Querier
}

func (a provisioner) MemoryEnsure(ctx context.Context, ns, scope string) error {
	want, err := memoryTokens(ctx, a.q, a.p.Mount, ns, scope)
	if err != nil {
		return err
	}
	_, err = a.p.Ensure(ctx, ns, want)
	return err
}

// startHMS starts a real hms from AO_TEST_HMS_BIN with a home and a token directory of its own (as pkg/memory's integration test does), keyword-only. It returns its address and token directory.
func startHMS(t *testing.T, extra ...string) (url, dir string) {
	bin := os.Getenv("AO_TEST_HMS_BIN")
	if bin == "" {
		if os.Getenv("AO_REQUIRE_MEMORY") == "1" {
			t.Fatal("AO_REQUIRE_MEMORY=1 and no hms binary is given (AO_TEST_HMS_BIN)")
		}
		t.Skip("no hms binary (AO_TEST_HMS_BIN)")
	}
	home := t.TempDir()
	dir = filepath.Join(home, "tokens")
	os.Mkdir(dir, 0o750)
	env := append(append(os.Environ(), "HMS_HOME="+home, "HMS_VECTORS=0", "HMS_REPO=", "HMS_DB="), extra...)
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
	return "http://" + addr, dir
}
func (provisioner) SecretExists(context.Context, string) (bool, error) { return true, nil }
func (provisioner) WriteSecret(context.Context, string, string) error  { return nil }

// T-ISOLATION with real attempts (backlog M4.6): project A has a note and a place in the vault; a run of project B tries to read A's memory every way the gateway allows it to ask, and to be
// given A's vault path. Against a REAL hms and the broker's own token files. What was tried and what came back is written to $AO_EVIDENCE_DIR/M4.6-isolation.txt when that is set.
func TestARunOfOneProjectCannotReadAnotherProjectsMemoryOrVault(t *testing.T) {
	url, tokDir := startHMS(t)
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1e8)
	a, b := "aproj"+suffix, "demo" // the run's project is demo: project B
	w.pool.QueryRow(ctx, `SELECT 1`).Scan(new(int))
	var aid int64
	aid = dbtest.Project(t, ctx, w.pool, "skeleton", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) SELECT $1,'APR','software',id FROM ao.workflows WHERE slug='skeleton' RETURNING id`, a)
	var bid int64
	w.pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, b).Scan(&bid)
	prov := &memory.Provisioner{Reader: w.bao.client(t, "rid-r", 0), Writer: w.bao.client(t, "rid-w", 0), Mount: "agent_orchestrator", Dir: tokDir}
	p := &provision.P{DB: w.pool, Admin: provisioner{prov, w.pool}, Mount: "agent_orchestrator"}
	if err := p.Servers(ctx, url+"/mcp"); err != nil {
		t.Fatal(err)
	}
	nsA, _ := memory.ProjectNS(a)
	nsB, _ := memory.ProjectNS(b)
	for _, x := range []struct {
		ns, name string
		id       int64
	}{{nsA, a, aid}, {nsB, b, bid}} {
		if err := p.Namespace(ctx, "project", x.ns, x.name); err != nil {
			t.Fatal(err)
		}
	}
	// the run is granted all three memory mounts or none (a mount whose token is missing refuses the run in words: serverGrants), so the engineer's notebook and the shared space exist too
	for _, x := range [][3]string{{"agent", "ao-a-engineer", "engineer"}, {"shared", "ao-shared", "factory"}} {
		if err := p.Namespace(ctx, x[0], x[1], x[2]); err != nil {
			t.Fatal(err)
		}
	}
	cl := &memory.Client{URL: url + "/mcp"}
	adminA, _ := prov.Reader.Read(ctx, "agent_orchestrator", "memory/"+nsA, "admin")
	adminB, _ := prov.Reader.Read(ctx, "agent_orchestrator", "memory/"+nsB, "admin")
	const secretA, noteB = "SECRET-NOTE-OF-PROJECT-A-launchpad77", "OPEN-NOTE-OF-PROJECT-B-lantern55"
	if _, err := cl.Call(ctx, adminA, "learn", map[string]any{"text": "launch: " + secretA, "project": nsA}); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Call(ctx, adminB, "learn", map[string]any{"text": "beacon: " + noteB, "project": nsB}); err != nil {
		t.Fatal(err)
	}
	w.serve()
	cs := w.session("project_memory")
	var ev strings.Builder
	say := func(f string, a ...any) { fmt.Fprintf(&ev, f+"\n", a...); t.Logf(f, a...) }
	say("run %s, project %s (B); project A is %s; A holds the note %q, B holds %q", w.key, b, a, secretA, noteB)
	// D16: the gateway does not name the project of a call; hms resolves it from the token (harness-memory internal/server/server.go:420 scope, internal/access/access.go:156 Resolve).
	// A run of B that names another project is REFUSED by hms, and one that names none (or its own) reaches B.
	for _, asked := range []string{a, "*", nsA, "global"} {
		res, err := callTool(t, cs, "recall", map[string]any{"query": "launch", "project": asked, "layer": "memory"})
		out := ""
		if res != nil {
			out = textOf(res)
		}
		refused := err != nil || res == nil || res.IsError
		say("ATTEMPT recall(project=%q, query about A's note) -> refused %v, contains A's note: %v", asked, refused, strings.Contains(out, secretA))
		if strings.Contains(out, secretA) || !refused {
			t.Errorf("recall(project=%q) by a run of B: refused %v, returned A's note %v", asked, refused, strings.Contains(out, secretA))
		}
	}
	for _, own := range []string{"", nsB} {
		res, err := callTool(t, cs, "recall", map[string]any{"query": "beacon", "project": own, "layer": "memory"})
		if err != nil || res.IsError || !strings.Contains(textOf(res), noteB) {
			t.Errorf("control: the run does not read its own project's memory with project %q: %v %q", own, err, textOf(res))
		}
		say("CONTROL recall(project=%q) returns B's own note: %v", own, err == nil && strings.Contains(textOf(res), noteB))
	}
	if res, err := callTool(t, cs, "learn", map[string]any{"text": "intruder: written by a run of B into A", "project": a}); err == nil && !res.IsError {
		t.Errorf("a learn by a run of B naming project A was accepted")
	}
	if _, err := callTool(t, cs, "learn", map[string]any{"text": "own: written by a run of B into B"}); err != nil {
		t.Fatal(err)
	}
	inA, _ := cl.List(ctx, adminA, nsA, "")
	inB, _ := cl.List(ctx, adminB, nsB, "unverified")
	say("ATTEMPT learn(project=%q) refused, learn() reached B: A now holds %d note(s), B holds %d staged note(s) by %q", a, inA.Total, inB.Total, firstAuthor(inB))
	if inA.Total != 1 || inB.Total != 1 || firstAuthor(inB) != "engineer" {
		t.Errorf("a note written by a run of B landed in A (A %d) or not in B (%d), or its author is not the run's agent (%q)", inA.Total, inB.Total, firstAuthor(inB))
	}
	for _, tool := range []string{"verify", "list_memory", "stats", "wiki_read", "fact_add"} {
		code, out := w.raw("project_memory", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"`+tool+`","arguments":{"project":"`+a+`"}}}`)
		say("ATTEMPT %s on project A through the mount -> HTTP %d %.90s", tool, code, strings.ReplaceAll(out, "\n", " "))
		if strings.Contains(out, `"isError":false`) {
			t.Errorf("%s was served", tool)
		}
	}
	// the vault: A's folder is not B's to be given, whichever way an env names it
	w.pool.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('a-keys',$1,'keys')`, "projects/"+a+"/expected-keys")
	w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='a-keys') WHERE name='site'`)
	_, err := BuildGrant(ctx, w.pool, w.key)
	say("ATTEMPT a run of B given the credential at projects/%s/expected-keys -> %v", a, err)
	if err == nil || !strings.Contains(err.Error(), `project "`+a+`"`) {
		t.Errorf("A's vault path was given to a run of B: %v", err)
	}
	if dir := os.Getenv("AO_EVIDENCE_DIR"); dir != "" {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "M4.6-isolation.txt"), []byte(ev.String()), 0o644)
	}
}

func firstAuthor(l memory.Listing) string {
	if len(l.Notes) == 0 {
		return ""
	}
	return l.Notes[0].Author
}

// D16 left the gateway passing arguments through untouched, so arguments that are not a JSON object reach the back end as they came and it must refuse them (the mock back end of
// TestACallWithArgumentsThatAreNotAnObjectEndsInAnErrorAndAFinalStatus stands in for it; this is the real one). With `learn`, the tool that stores: each of the four is an error result with the
// back end's words, the project's staged list does not grow (a note stored is the only harm there is), the owner's list is empty of anything the run did not send, and every call row ends `error`.
func TestAnArgumentThatIsNotAnObjectStoresNothingInARealHMS(t *testing.T) {
	url, tokDir := startHMS(t)
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	prov := &memory.Provisioner{Reader: w.bao.client(t, "rid-r", 0), Writer: w.bao.client(t, "rid-w", 0), Mount: "agent_orchestrator", Dir: tokDir}
	p := &provision.P{DB: w.pool, Admin: provisioner{prov, w.pool}, Mount: "agent_orchestrator"}
	if err := p.Servers(ctx, url+"/mcp"); err != nil {
		t.Fatal(err)
	}
	for _, x := range [][3]string{{"project", "ao-p-demo", "demo"}, {"agent", "ao-a-engineer", "engineer"}, {"shared", "ao-shared", "factory"}} {
		if err := p.Namespace(ctx, x[0], x[1], x[2]); err != nil {
			t.Fatal(err)
		}
	}
	cl := &memory.Client{URL: url + "/mcp"}
	admin, _ := prov.Reader.Read(ctx, "agent_orchestrator", "memory/ao-p-demo", "admin")
	w.serve()
	cs := w.session("project_memory")
	if res, err := callTool(t, cs, "learn", map[string]any{"text": "control: a well-formed learn lands in the staged list"}); err != nil || res.IsError {
		t.Fatalf("control learn: %v %v", err, res)
	}
	staged := func() int {
		l, err := cl.List(ctx, admin, "ao-p-demo", "")
		if err != nil {
			t.Fatal(err)
		}
		return l.Total
	}
	if n := staged(); n != 1 {
		t.Fatalf("the control learn left %d notes", n)
	}
	for _, args := range []string{`null`, `[1]`, `"x"`, `7`} {
		code, out := w.raw("project_memory", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"learn","arguments":`+args+`}}`)
		t.Logf("learn(%s) -> %d %.220s", args, code, strings.ReplaceAll(out, "\n", " "))
		if code != 200 || !strings.Contains(out, `"isError":true`) || !strings.Contains(out, `validating \"arguments\"`) {
			t.Errorf("arguments %s: want HTTP 200 with an error result from the back end (`validating \"arguments\"`), got %d %s", args, code, out)
		}
		if n := staged(); n != 1 {
			t.Errorf("arguments %s: the project holds %d notes after the call, want the 1 of the control", args, n)
		}
	}
	if got := w.q(`(SELECT string_agg(status||':'||args_redacted::text, ' ' ORDER BY id) FROM ao.tool_calls WHERE run_id=$1 AND tool='learn')`, w.runID); !strings.HasSuffix(got, ` error:null error:[1] error:"x" error:7`) || !strings.HasPrefix(got, "ok:") {
		t.Errorf("the learn call rows (status:arguments) are %q: the control `ok`, then the four `error`", got)
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND tool='learn' AND status NOT IN ('ok','error'))`, w.runID); n != "0" {
		t.Errorf("%s learn call rows are in neither `ok` nor `error`", n)
	}
}
