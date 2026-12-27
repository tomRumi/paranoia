package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/curate"
	"agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/memory"
)

// curateHelper is ao-hms-curate.socket for a test: every connection runs the box's helper script with the connection as its input and output.
func curateHelper(t *testing.T, hmsEnv []string) string {
	script, err := filepath.Abs("../../ops/memory/ao-hms-curate")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "cur")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				cmd := exec.Command("bash", script, os.Getenv("AO_TEST_HMS_BIN"))
				cmd.Env = append(os.Environ(), hmsEnv...)
				in, _ := cmd.StdinPipe()
				cmd.Stdout = conn
				cmd.Stderr = os.Stderr
				if err := cmd.Start(); err != nil {
					t.Error(err)
					return
				}
				go func() { io.Copy(in, conn); in.Close() }()
				cmd.Wait()
			}()
		}
	}()
	return sock
}

// fakeEmbedder answers Ollama's embed call with one vector per input.
func fakeEmbedder(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Input json.RawMessage `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		var many []string
		if json.Unmarshal(in.Input, &many) != nil {
			many = []string{""}
		}
		v := make([]float32, 768) // the same for every text: whatever is embedded is found
		v[0] = 1
		out := make([][]float32, len(many))
		for i := range out {
			out[i] = v
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": out})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// PAR-232 end to end against a REAL hms: the app's duty, the broker's admin socket, the box's helper script, the service's own curate command. Only the model runs are stood in for.
// Four rounds of the largest batch the service gives (40 notes, each near its 500 characters) grow five pages until the message and the answer are some 200 KB each.
func TestTheMemoryIsCuratedByTheServicesOwnCommands(t *testing.T) {
	url, tokDir := startHMS(t)
	home := filepath.Dir(tokDir)
	env := []string{"HMS_HOME=" + home, "HMS_VECTORS=0", "HMS_REPO=", "HMS_DB="}
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	const ns = "ao-p-demo"
	prov := &memory.Provisioner{Reader: w.bao.client(t, "rid-r", 0), Writer: w.bao.client(t, "rid-w", 0), Mount: "agent_orchestrator", Dir: tokDir}
	if _, err := prov.Ensure(ctx, ns, memory.TokensOf("project", "engineer")); err != nil {
		t.Fatal(err)
	}
	token := func(field string) string {
		v, err := w.bao.client(t, "rid-r", 0).Read(ctx, "agent_orchestrator", "memory/"+ns, field)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	admin, agentTok := token(string(memory.Admin)), token(memory.RunField("engineer"))
	cl := &memory.Client{URL: url + "/mcp"}
	call := func(tok, tool string, args map[string]any) string {
		t.Helper()
		out, err := cl.Call(ctx, tok, tool, args)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return out
	}
	long := strings.Repeat("the deploy needs a restore point before it starts. ", 9)
	round := 0
	teach := func() {
		round++
		for i := range 40 {
			call(agentTok, "learn", map[string]any{"text": "page/deploy: fact " + strings.Repeat("y", round) + " " + strings.Repeat("x", i) + " " + long, "project": ns})
		}
	}
	w.exec(t, `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('memory/ao-p-demo/admin','x','admin') ON CONFLICT DO NOTHING`)
	w.exec(t, `UPDATE ao.projects SET archived_at=now() WHERE slug<>'demo'`)

	sockDir, err := os.MkdirTemp("", "adm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	adm := &Admin{B: &Broker{Pool: w.pool}, CurateSock: curateHelper(t, env)}
	actx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	sock := filepath.Join(sockDir, "b.sock")
	go adm.Serve(actx, sock)
	for i := 0; ; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		} else if i > 100 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	ac := AdminClient{Sock: sock}

	for _, bad := range []string{"ao-p-nothere", "ao-a-engineer", "ao-p-demo/x"} {
		if _, err := ac.MemoryCurate(ctx, bad, "pending", 1, ""); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := ac.MemoryCurate(ctx, ns, "pending", 41, ""); err == nil || !strings.Contains(err.Error(), "at most 40") {
		t.Errorf("41 notes: %v", err)
	}

	var c *curate.Curator
	var largest, answered int
	line := regexp.MustCompile(`(?m)^\{"id".*\}$`)
	c = &curate.Curator{DB: w.pool,
		Notes: func(ctx context.Context, ns string) ([]memory.Note, error) {
			l, err := cl.List(ctx, admin, ns, "")
			return l.Notes, err
		},
		Call: func(ctx context.Context, _, tool string, args map[string]any) (string, error) {
			return cl.Call(ctx, admin, tool, args)
		},
		Pending: func(ctx context.Context, ns string, max int) ([]byte, error) {
			out, err := ac.MemoryCurate(ctx, ns, "pending", max, "")
			return []byte(out), err
		},
		Submit: func(ctx context.Context, ns, answer string) (string, error) {
			return ac.MemoryCurate(ctx, ns, "submit", 1, answer)
		},
		Fire: func(ctx context.Context, chatID, _ int64, _, text string) (chat.Result, error) {
			largest = max(largest, len(text))
			if _, in, ok := strings.Cut(text, "\nInput:\n"); ok {
				var batch struct {
					Notes []struct {
						ID   string `json:"id"`
						Text string `json:"text"`
					} `json:"notes"`
					Related []struct {
						Title string `json:"title"`
						Hash  string `json:"hash"`
						Body  string `json:"body"`
					} `json:"related"`
				}
				if err := json.Unmarshal([]byte(in), &batch); err != nil {
					return chat.Result{}, err
				}
				// five pages, each grown to about what the service still hands over whole (a file of 40000 bytes) and no more than it takes in (the old page, three times the notes, 2000)
				old := map[string]int{}
				for i, p := range batch.Related {
					old[p.Title] = i
				}
				var pages []any
				for p := range 5 {
					title := "Deploy " + string(rune('A'+p))
					body, hash, added := "# "+title+"\n", "", 0
					if i, ok := old[title]; ok {
						body, hash = batch.Related[i].Body, batch.Related[i].Hash
					}
					var ids []string
					was := len(body)
					for i, n := range batch.Notes {
						if i%5 == p {
							ids, added = append(ids, n.ID), added+len(n.Text)
							body += "- " + n.Text + "\n" // the service sends a note whose words are not in the page to Unsorted
						}
					}
					for i := 0; len(body) < min(was+3*added+1500, 39_000); i++ {
						body += "A restore point is taken before a deploy starts, step " + strings.Repeat("z", i%40+1) + ".\n"
					}
					pages = append(pages, map[string]any{"title": title, "summary": "how a deploy goes", "tags": []string{"ops"}, "body": body, "notes": ids, "base_hash": hash})
				}
				answer, _ := json.Marshal(map[string]any{"pages": pages})
				answered = len(answer)
				if _, err := c.SubmitPages(ctx, chatID, string(answer)); err != nil {
					return chat.Result{}, err
				}
				return chat.Result{Status: schedules.OK}, nil
			}
			for _, l := range line.FindAllString(text, -1) {
				var n struct{ ID string }
				if err := json.Unmarshal([]byte(l), &n); err != nil {
					return chat.Result{}, err
				}
				if _, err := c.Decide(ctx, chatID, n.ID, "verify"); err != nil {
					return chat.Result{}, err
				}
			}
			return chat.Result{Status: schedules.OK}, nil
		}}

	var own int64
	if err := w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, id FROM ao.agents WHERE name='deputy-owner' RETURNING id`).Scan(&own); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		teach()
		start := time.Now()
		res := c.Run(ctx, schedules.Claimed{ChatID: own})
		var body string
		w.pool.QueryRow(ctx, `SELECT body FROM ao.messages WHERE chat_id=$1 ORDER BY id DESC LIMIT 1`, own).Scan(&body)
		t.Logf("in %s: %+v\n%s\nlargest message so far %d bytes, answer %d bytes", time.Since(start).Round(time.Millisecond), res, body, largest, answered)
		if res.Status != schedules.OK || !strings.Contains(body, "40 verified, 0 retired, 0 left unverified, 40 merged") || strings.Contains(body, "Unsorted") {
			t.Fatalf("round %d: %+v: %s", round, res, body)
		}
	}
	if largest < 180_000 || answered < 180_000 {
		t.Errorf("message %d and answer %d bytes: not the sizes this test is for", largest, answered)
	}
	if l, err := cl.List(ctx, admin, ns, ""); err != nil || len(l.Notes) != 0 {
		t.Errorf("notes left after the merge: %d %v", len(l.Notes), err)
	}
	if out := call(admin, "recall", map[string]any{"query": "restore point before a deploy", "project": ns}); !strings.Contains(out, "Deploy") {
		t.Errorf("recall does not find the merged page: %s", out)
	}
}

// A page the curate command writes beside the running service is found by meaning: the command embeds it, and the service takes the new vectors in at its next write. Until then a
// recall by meaning alone does not see it (a fault of the service, which loads its vectors on its own writes only); words find it at once.
func TestAPageSubmittedOutsideTheServiceIsFoundByVector(t *testing.T) {
	embed := fakeEmbedder(t)
	vec := []string{"HMS_VECTORS=1", "HMS_EMBED_URL=" + embed}
	url, tokDir := startHMS(t, vec...)
	env := append([]string{"HMS_HOME=" + filepath.Dir(tokDir), "HMS_REPO=", "HMS_DB="}, vec...)
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	const ns = "ao-p-demo"
	prov := &memory.Provisioner{Reader: w.bao.client(t, "rid-r", 0), Writer: w.bao.client(t, "rid-w", 0), Mount: "agent_orchestrator", Dir: tokDir}
	if _, err := prov.Ensure(ctx, ns, memory.TokensOf("project", "engineer")); err != nil {
		t.Fatal(err)
	}
	admin, err := w.bao.client(t, "rid-r", 0).Read(ctx, "agent_orchestrator", "memory/"+ns, string(memory.Admin))
	if err != nil {
		t.Fatal(err)
	}
	cl := &memory.Client{URL: url + "/mcp"}
	call := func(tool string, args map[string]any) string {
		t.Helper()
		out, err := cl.Call(ctx, admin, tool, args)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return out
	}
	call("learn", map[string]any{"text": "page/deploy: a restore point comes first", "project": ns})
	l, err := cl.List(ctx, admin, ns, "")
	if err != nil || len(l.Notes) != 1 {
		t.Fatal(l, err)
	}
	answer, _ := json.Marshal(map[string]any{"pages": []any{map[string]any{"title": "Deploy", "summary": "how a deploy goes", "body": "# Deploy\n\npage/deploy: a restore point comes first\n", "notes": []string{filepath.Base(l.Notes[0].ID)}, "base_hash": ""}}})
	sock := curateHelper(t, env)
	out, err := askCurate(ctx, sock, fmt.Sprintf("submit %s %d\n%s", ns, len(answer), answer))
	if err != nil || !strings.Contains(out, "1 notes merged") {
		t.Fatal(out, err)
	}
	find := func() string {
		return call("recall", map[string]any{"query": "qqqq zzzz", "layer": "wiki", "project": ns})
	} // no word of the page
	if words := call("recall", map[string]any{"query": "restore point", "layer": "wiki", "project": ns}); !strings.Contains(words, "Deploy.md") {
		t.Errorf("recall by words does not find the page: %s", words)
	}
	t.Logf("by meaning, before any write by the service: %s", find())
	call("learn", map[string]any{"text": "another note", "project": ns})
	got := find()
	if !strings.Contains(got, "Deploy.md") || strings.Contains(got, "vectors unavailable") {
		t.Errorf("after a write by the service, recall by meaning alone does not find the page: %s", got)
	}
}

// A curation run is granted the one tool of its step and nothing else.
func TestACurationRunIsGrantedItsStepsToolAlone(t *testing.T) {
	for step, tool := range map[string]string{"decide": contract.CurateNoteTool, "merge": contract.SubmitPagesTool} {
		w, _ := memoryWorld(t, "rw")
		chatID := chatRun(t, w)
		w.exec(t, `UPDATE ao.chats SET curates_step=$2 WHERE id=$1`, chatID, step)
		g := Grant{RunID: w.runID, FactoryTools: []string{"submit_result"}, Files: []FileGrant{{}},
			Servers: []ServerGrant{{Name: "project_memory", Tools: []string{"learn"}}, {Name: deputyToolsServer, Tools: []string{"query_db", "move_card", contract.CurateNoteTool, contract.SubmitPagesTool}}}}
		if err := narrowWoken(context.Background(), w.pool, &g); err != nil {
			t.Fatal(err)
		}
		if len(g.Servers) != 1 || g.Servers[0].Name != deputyToolsServer || !slices.Equal(g.Servers[0].Tools, []string{tool}) || g.Files != nil || g.FactoryTools != nil {
			t.Errorf("%s: granted %+v, files %v, factory tools %v", step, g.Servers, g.Files, g.FactoryTools)
		}
	}
}
