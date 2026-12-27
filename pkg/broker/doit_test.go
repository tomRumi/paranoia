package broker

// "Do it" sends exactly the call the owner saw, or the call was never held; and what became of a sent call is said as it is.

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
)

func attendedChat(t *testing.T, w *world) int64 {
	t.Helper()
	id := chatRun(t, w)
	w.exec(t, `UPDATE ao.runs SET attended=true, open_egress=true WHERE id=$1`, w.runID)
	return id
}

// hold makes the call with exactly these bytes, as an agent's client that escapes nothing does, and returns what the agent is told.
func hold(t *testing.T, w *world, server, tool, args string) *mcp.CallToolResult {
	t.Helper()
	w.b.mu.Lock()
	g := w.b.runs[w.key].gateway(server)
	w.b.mu.Unlock()
	res, err := g.callHandler(tool, "write")(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: tool, Arguments: json.RawMessage(args)}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// claim is the app's Do it on the newest held call.
func claim(t *testing.T, w *world) int64 {
	t.Helper()
	var id int64
	if err := w.pool.QueryRow(context.Background(), `UPDATE ao.proposals SET status='running' WHERE id=(SELECT max(id) FROM ao.proposals WHERE status='pending') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// htmlArgs is a compact call of exactly n bytes, full of the signs a second encoding would make six times longer.
func htmlArgs(n int) string {
	v := strings.Repeat("<p a&b>", n/7+1)
	return `{"v":"` + v[:n-len(`{"v":""}`)] + `"}`
}

func decoded(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v: %.200s", err, s)
	}
	return v
}

func TestDoItSendsExactlyTheArgumentsThatAreShown(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	chat := attendedChat(t, w)
	w.serve()
	w.session("site")
	args := htmlArgs(storedMax)
	if res := hold(t, w, "site", "update_page", args); res.IsError {
		t.Fatalf("a call of %d bytes was not held: %s", len(args), textOf(res))
	}
	shown := w.q(`(SELECT args::text FROM ao.proposals WHERE chat_id=$1)`, chat)
	if !reflect.DeepEqual(decoded(t, shown), decoded(t, args)) {
		t.Fatalf("stored %.200s", shown)
	}
	if out, err := w.b.RunProposal(context.Background(), claim(t, w)); err != nil || out != "updated" {
		t.Fatalf("%q %v", out, err)
	}
	got, _ := w.up.args.Load().(string)
	if !reflect.DeepEqual(decoded(t, got), decoded(t, shown)) {
		t.Fatalf("the server got %.200s", got)
	}
}

func TestACallThatCannotBeHeldWholeIsRefused(t *testing.T) {
	for _, c := range []struct {
		name, args, want string
		spoil            func(w *world)
	}{
		{"one byte too long", htmlArgs(storedMax + 1), "too large", nil},
		{"numbers the database writes out", `{"n":[` + strings.Repeat("1e100000,", 100) + `1]}`, "too large", nil},
		{"a small number the database writes out", `{"n":1E-9000}`, "too large", nil},
		{"small exponents that add up", `{"n":[` + strings.Repeat("1e400,", 30) + `1]}`, "too large", nil},
		{"a secret of the run", `{"v":"` + upstreamToken + `"}`, "secret values", nil},
		{"secrets unreadable", `{"v":"x"}`, "could not be read", func(w *world) {
			w.bao.failReads = true
			w.b.Vault.Forget("agent_orchestrator", "ci/up")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, opts{mode: "rw"})
			attendedChat(t, w)
			w.serve()
			w.session("site")
			if c.spoil != nil {
				c.spoil(w)
			}
			res := hold(t, w, "site", "update_page", c.args)
			if !res.IsError || !strings.Contains(textOf(res), "not made") || !strings.Contains(textOf(res), c.want) || strings.Contains(textOf(res), upstreamToken) {
				t.Fatalf("%v %s", res.IsError, textOf(res))
			}
			if n := w.q(`(SELECT count(*) FROM ao.proposals)`); n != "0" || w.up.count("update_page") != 0 {
				t.Fatalf("%s proposals, %d sends", n, w.up.count("update_page"))
			}
			if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE args_redacted::text LIKE '%'||$1||'%' OR coalesce(refusal,'') LIKE '%'||$1||'%')`, upstreamToken); n != "0" {
				t.Fatalf("the secret is in %s tool_calls rows", n)
			}
		})
	}
}

// A row held by an earlier version as the mark for too long a call is not sent as that mark.
func TestAnOldTruncatedRowIsNotSent(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	attendedChat(t, w)
	w.serve()
	w.session("site")
	hold(t, w, "site", "update_page", `{"v":"x"}`)
	id := claim(t, w)
	w.exec(t, `UPDATE ao.proposals SET args='{"truncated":true}' WHERE id=$1`, id)
	_, err := w.b.RunProposal(context.Background(), id)
	if err == nil || errors.Is(err, contract.ErrOutcomeUnknown) || !strings.Contains(err.Error(), "not made") || w.up.count("update_page") != 0 {
		t.Fatalf("%v, %d sends", err, w.up.count("update_page"))
	}
}

func heldSlowCall(t *testing.T, limit time.Duration) (*world, int64) {
	t.Helper()
	w := newWorld(t, opts{mode: "rw"})
	w.up.block = make(chan struct{})
	attendedChat(t, w)
	w.serve()
	w.b.CallLimit = limit
	w.session("site")
	hold(t, w, "site", "update_page", `{"v":"slow"}`)
	return w, claim(t, w)
}

// The one bound is the tool call limit, and whoever asked going away does not cut the call.
func TestASlowConfirmedCallEndsWithItsRealResult(t *testing.T) {
	w, id := heldSlowCall(t, 30*time.Second)
	ctx, leave := context.WithCancel(context.Background())
	time.AfterFunc(time.Second, leave)
	time.AfterFunc(3*time.Second, func() { close(w.up.block) })
	out, err := w.b.RunProposal(ctx, id)
	if err != nil || out != "updated" || w.up.count("update_page") != 1 || w.calls("update_page", "ok") != "1" {
		t.Fatalf("%q %v, %d sends", out, err, w.up.count("update_page"))
	}
}

func TestAConfirmedCallOverTheLimitOrCutOffIsUnknownAndSentOnce(t *testing.T) {
	check := func(t *testing.T, w *world, err error, want string) {
		t.Helper()
		if !errors.Is(err, contract.ErrOutcomeUnknown) || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v", err)
		}
		time.Sleep(500 * time.Millisecond)
		if n := w.up.count("update_page"); n != 1 || w.calls("update_page", "unknown") != "1" || w.calls("update_page", "sent") != "0" {
			t.Fatalf("%d sends, unknown=%s sent=%s", n, w.calls("update_page", "unknown"), w.calls("update_page", "sent"))
		}
	}
	t.Run("over the limit", func(t *testing.T) {
		w, id := heldSlowCall(t, 3*time.Second)
		t.Cleanup(func() { close(w.up.block) })
		_, err := w.b.RunProposal(context.Background(), id)
		check(t, w, err, "tool call time limit")
	})
	t.Run("connection lost", func(t *testing.T) {
		w := newWorld(t, opts{mode: "rw"})
		attendedChat(t, w)
		w.serve()
		w.session("site")
		hold(t, w, "site", "update_page", `{"v":"x"}`)
		w.up.cut.Store(true)
		_, err := w.b.RunProposal(context.Background(), claim(t, w))
		check(t, w, err, "was lost")
	})
}

// The built-in SSH server says what became of a command; a command that never started did not happen.
func TestAConfirmedSSHCommandEndsAsWhatBecameOfIt(t *testing.T) {
	w, s := sshWorld(t, "rw")
	attendedChat(t, w)
	w.serve()
	w.allowLoopback()
	w.session("hosts")
	w.exec(t, `UPDATE ao.settings SET value='2' WHERE key=$1`, config.SSHTimeoutSeconds.Name)
	run := func(host, command string) error {
		a, _ := json.Marshal(map[string]any{"host": host, "user": "deploy", "command": command})
		if res := hold(t, w, "hosts", "run", string(a)); res.IsError {
			t.Fatal(textOf(res))
		}
		_, err := w.b.RunProposal(context.Background(), claim(t, w))
		return err
	}
	if err := run(s.addr, "echo"); err != nil {
		t.Fatal(err)
	}
	if err := run(s.addr, "wait"); !errors.Is(err, contract.ErrOutcomeUnknown) {
		t.Errorf("over the SSH limit: %v", err)
	}
	before := len(s.ran)
	err := run("127.0.0.1:9", "echo")
	if err == nil || errors.Is(err, contract.ErrOutcomeUnknown) || errors.Is(err, contract.ErrServerAnswered) || len(s.ran) != before {
		t.Errorf("a host that cannot be reached: %v", err)
	}
}

// What the app is told: the status, the words of a broker an update left running, and a lost answer.
func TestTheAdminClientTypesWhatBecameOfAConfirmedCall(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "a.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var status int
	var body string
	var drop bool
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if drop {
			c, _, _ := rw.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		rw.WriteHeader(status)
		rw.Write([]byte(body))
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	c := AdminClient{Sock: sock}
	for _, x := range []struct {
		status            int
		body              string
		unknown, answered bool
	}{
		{504, "the outcome is UNKNOWN", true, false},
		{422, "site gave no answer: the outcome is UNKNOWN", true, false},
		{502, "site answered with an error: no", false, true},
		{502, "site answered with an error: 2 UNKNOWN: column price is not there; nothing was written", false, true},
		{422, "site answered with an error: no", false, true},
		{422, "the call was not made", false, false},
		{200, "not json", true, false},
	} {
		status, body = x.status, x.body
		_, err := c.RunProposal(context.Background(), 1)
		if err == nil || errors.Is(err, contract.ErrOutcomeUnknown) != x.unknown || errors.Is(err, contract.ErrServerAnswered) != x.answered {
			t.Errorf("%d %q: %v", x.status, x.body, err)
		}
	}
	drop = true
	if _, err := c.RunProposal(context.Background(), 1); !errors.Is(err, contract.ErrOutcomeUnknown) {
		t.Errorf("a lost answer: %v", err)
	}
	if _, err := (AdminClient{Sock: sock + ".none"}).RunProposal(context.Background(), 1); err == nil || errors.Is(err, contract.ErrOutcomeUnknown) {
		t.Errorf("a broker that is not there: %v", err)
	}
}

// A server's words with a zero byte or broken UTF-8 still settle the call's row.
func TestAnErrorTheDatabaseWouldRefuseStillSettlesTheCall(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	lr := &liveRun{b: w.b, grant: Grant{RunID: w.runID}}
	id, err := lr.logSent(context.Background(), w.b.Pool, "site", "update_page", "write", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	lr.logDone(id, "error", true, 1, nil, "a.txt\x00b.txt\xff")
	if n := w.calls("update_page", "error"); n != "1" {
		t.Fatalf("error rows: %s", n)
	}
}

// A server that prints a secret as UTF-16 puts a zero byte between its letters: dropping those bytes must not put the secret back together.
func TestASecretSplitByZeroBytesIsStillTakenOut(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	attendedChat(t, w)
	w.serve()
	w.session("site")
	g, err := BuildGrant(context.Background(), w.b.Pool, w.q(`(SELECT run_key FROM ao.runs WHERE id=$1)`, w.runID))
	if err != nil {
		t.Fatal(err)
	}
	lr := &liveRun{b: w.b, grant: g}
	split := strings.Join(strings.Split(upstreamToken, ""), "\x00")
	for _, failed := range []bool{false, true} {
		id, err := lr.logSent(context.Background(), w.b.Pool, "site", "update_page", "write", []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		out, err := lr.answered(*g.Server("site"), id, 1, &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: "key " + split}}})
		if err != nil {
			out = err.Error()
		}
		if !strings.Contains(out, "key [redacted]") || strings.Contains(out, upstreamToken) {
			t.Fatalf("%q", out)
		}
	}
	id, err := lr.logSent(context.Background(), w.b.Pool, "site", "update_page", "write", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	lr.logDone(id, "error", true, 1, nil, split)
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE refusal LIKE '%'||$1||'%')`, upstreamToken); n != "0" {
		t.Fatalf("the secret is in %s tool_calls rows", n)
	}
}
