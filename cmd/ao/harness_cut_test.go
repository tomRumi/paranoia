package main

// PAR-238: a secret that a cut goes through is not shown, not even partly. The chain here is the shipped one: the harness scripts, the log collector, the engine with the app's own
// wiring (fake containers), the broker's /redact over its socket, the run and card pages and the renderer of the next run. Run: testdb go test ./cmd/ao -run CutSecret

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/contract"
	deputytools "agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/runlog"
	"agent_orchestrator/pkg/secrets"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/runs"
	"agent_orchestrator/web/screens/work"
	"agent_orchestrator/web/webtest"
)

// made-up values, none of them real; in parts, so that the secret scan does not take them for real ones
const (
	cutEnvToken  = "envtokZr" + "2Xw9LmB4tVn8YcHs3PdGf6JaUe1Ro"
	cutFileToken = "filetokQ" + "m7Nc5Rk2Wd9Sx4Bv8Hj1Lp6Tg3Yz0A"
	cutLogin     = "Zk7pQv-deploy"
	cutPair      = "Zk7pQv-d" + "eploy:Kw8Fz3Tq6Vn1Xr4Jm9Pc2Hd7Gs5"
)

// put together at run time: the source holds no whole shape (ci/gates/canary.sh)
var cutShapes = []string{"ghp" + "_Zr2Xw9LmB4tVn8YcHs3PdGf6JaUe1RoTi5NvK", "sk" + "-Qm7Nc5Rk2Wd9Sx4Bv8Hj1Lp6Tg3Yz0AbCdE", "hvs" + ".Kw8Fz3Tq6Vn1Xr4Jm9Pc2Hd7Gs5LbMy", "AKI" + "AZR2XW9LMB4TVN8YC"}

// piece is the length of the longest part of secret that s holds.
func piece(s, secret string) int {
	for n := len(secret); n > 0; n-- {
		for i := 0; i+n <= len(secret); i++ {
			if strings.Contains(s, secret[i:i+n]) {
				return n
			}
		}
	}
	return 0
}

func noPiece(t *testing.T, where, s string, secretValues ...string) {
	t.Helper()
	for _, v := range secretValues {
		if n := piece(s, v); n >= 6 {
			i := strings.Index(s, v[:min(6, len(v))])
			t.Errorf("%s shows %d characters of %s…: %q", where, n, v[:4], s[max(0, i-60):max(0, min(len(s), i+60))])
		}
	}
}

func dots(n int) string { return strings.Repeat(". ", n)[:max(0, n)] }

// the events each harness's CLI writes
func toolEvent(h, command string) any {
	if h == "pi" {
		return map[string]any{"type": "tool_execution_start", "toolName": "Bash", "args": map[string]any{"command": command}}
	}
	return map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": command}}}}}
}

func textEvent(h, text string) any {
	part := []any{map[string]any{"type": "text", "text": text}}
	if h == "pi" {
		return map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "content": part}}
	}
	return map[string]any{"type": "assistant", "message": map[string]any{"content": part}}
}

// failEvent is claude's: a failed tool call whose text the harness keeps 200 characters of, before "result failed".
func failEvent(text string) any {
	return map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "is_error": true, "content": text}}}}
}

// harness runs events through the shipped run_streamed, redact_filter and FILTER of one harness and gives the lines of events.jsonl. Only run_streamed's fixed directories are
// repointed. toolLen other than 0 makes the harness keep that many characters of a tool call's input. The run holds cutEnvToken as environment and cutFileToken as a file.
func harness(t *testing.T, h string, toolLen int, events ...any) []string {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	d := t.TempDir()
	secrets := filepath.Join(d, "secrets")
	os.Mkdir(secrets, 0o700)
	os.WriteFile(filepath.Join(secrets, "token"), []byte(cutFileToken), 0o600)
	var in strings.Builder
	for _, e := range events {
		b, _ := json.Marshal(e)
		in.Write(append(b, '\n'))
	}
	os.WriteFile(filepath.Join(d, "in"), []byte(in.String()), 0o600)
	cutAt := ""
	if toolLen != 0 && toolLen != 200 {
		cutAt = fmt.Sprintf(`before="$FILTER"; FILTER="${FILTER//tostring|.\[0:200\]/tostring|.[0:%d]}"; [ "$FILTER" != "$before" ] || exit 9; `, toolLen)
	}
	c := exec.Command("bash", "-c", `. ../../harness/lib/common.sh; eval "$(sed -n "/^FILTER='/,/'\$/p" "$RUN_SCRIPT")"; `+cutAt+
		`eval "$(declare -f run_streamed | sed "s#/state/tmp#$D_TEST#g; s#/outbox#$D_TEST#g")"; run_streamed "$D_TEST/raw" "$FILTER" cat "$D_TEST/in"; finish_streamed; exit $RC`)
	c.Env = append(os.Environ(), "D_TEST="+d, "RUN_SCRIPT="+map[string]string{"claude": "../../harness/claude/run", "pi": "../../harness/pi/run"}[h], "FACTORY_SECRETS_DIR="+secrets, "CLAUDE_CODE_OAUTH_TOKEN="+cutEnvToken)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", h, err, out)
	}
	out, err := os.ReadFile(filepath.Join(d, "events.jsonl"))
	if err != nil {
		t.Fatalf("%s: %v", h, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(events) {
		t.Fatalf("%s: %d events made %d lines", h, len(events), len(lines))
	}
	return lines
}

func lineText(t *testing.T, line string) string {
	t.Helper()
	var l struct{ Text string }
	if err := json.Unmarshal([]byte(line), &l); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return l.Text
}

type cutRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	eng    engine.Engine
	render render.Renderer
	runDir string
	owner  int64
	redact runs.Redactor
	srv    *httptest.Server
	http   *http.Client
	col    *runlog.Collector
	files  []broker.FileGrant
	calls  map[int64]string // card: the last tool call its containers report
}

// newCutRig starts the engine and the two screens. held are the values the broker knows the runs were given; nil: there is no broker.
func newCutRig(t *testing.T, held []string) *cutRig {
	t.Helper()
	dsn := dbtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &cutRig{t: t, ctx: ctx, pool: pool, runDir: t.TempDir(), render: render.Renderer{Pool: pool}, calls: map[int64]string{}}
	if held != nil {
		r.redact, r.files = cutBroker(t, ctx, pool, held)
	}
	r.col = &runlog.Collector{DB: pool, RunDir: r.runDir, Mask: deputytools.RedactPatterns}
	hash, _ := core.HashPassword("a long enough password")
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&r.owner)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'boss','boss','owner',$2)`, r.owner, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET wip_limit=100 WHERE slug='demo'`); err != nil { // many cards at once
		t.Fatal(err)
	}
	fl := fakes.New()
	deps := engineDeps(&instance{pool: pool, redact: r.redact}) // what serve gives the engine
	deps.Launcher, deps.Ready, deps.Connector = fl, nil, nil
	r.eng, err = engine.New(pool, deps, engine.Config{Safety: 100 * time.Millisecond, RunPoll: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	one, zero := int64(1), int64(0)
	fl.Script = func(sp contract.WakeSpec) fakes.Behaviour {
		var card int64
		g, err := broker.BuildGrant(ctx, pool, sp.RunKey) // the grant the broker records when the run opens, with the held values as its credential files
		if err == nil {
			g.Files, card = r.files, g.CardID
			_, err = broker.RecordGrant(ctx, pool, g, r.runDir)
		}
		if err != nil {
			t.Error(err)
		}
		return fakes.Behaviour{After: 20 * time.Millisecond, Exit: 13, Limits: &contract.LimitCounts{PidsMax: &one, OOM: &zero, OOMKill: &zero}, LastCall: r.calls[card]}
	}
	done := make(chan struct{})
	go func() { r.eng.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	srv := core.New(pool, 1)
	runs.Register(runs.Deps{Core: srv, DB: pool, RunDir: r.runDir, Redact: r.redact})
	work.Register(work.Deps{Core: srv, DB: pool, Eng: r.eng, Cards: &store.Cards{DB: pool, Files: t.TempDir()}})
	r.srv = httptest.NewServer(srv.Handler())
	t.Cleanup(r.srv.Close)
	jar, _ := cookiejar.New(nil)
	r.http = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(r.http, r.srv.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return r
}

// cutBroker serves the broker's admin socket with a vault that holds values, and gives the app's client of it and the grant that names them for a run.
func cutBroker(t *testing.T, ctx context.Context, pool *pgxpool.Pool, values []string) (runs.Redactor, []broker.FileGrant) {
	t.Helper()
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/v1/auth/approle/login" {
			io.WriteString(w, `{"auth":{"client_token":"t","lease_duration":3600}}`)
			return
		}
		var i int
		fmt.Sscanf(q.URL.Path, "/v1/projects/data/cut/%d", &i)
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"value": values[i]}, "metadata": map[string]any{"version": 1}}})
	}))
	t.Cleanup(vault.Close)
	d := t.TempDir()
	role := secrets.Role{RoleIDFile: filepath.Join(d, "r"), SecretIDFile: filepath.Join(d, "s")}
	os.WriteFile(role.RoleIDFile, []byte("r"), 0o600)
	os.WriteFile(role.SecretIDFile, []byte("s"), 0o600)
	var files []broker.FileGrant
	for i := range values {
		files = append(files, broker.FileGrant{File: fmt.Sprint("f", i), Ref: &broker.SecretRef{Name: fmt.Sprint("cut-", i), Mount: "projects", Path: fmt.Sprint("cut/", i), Field: "value"}})
	}
	sock := filepath.Join(d, "a.sock")
	a := &broker.Admin{B: &broker.Broker{Pool: pool, Vault: &secrets.Client{Addr: vault.URL, Role: role}}}
	go a.Serve(ctx, sock)
	for i := 0; ; i++ {
		c, err := net.Dial("unix", sock)
		if err == nil {
			c.Close()
			return &broker.Opener{Admin: sock}, files
		}
		if i == 100 {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// atLimit puts a card to work whose containers end at their process limit with lastCall running, and waits until its retries are used up.
func (r *cutRig) atLimit(lastCall string) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug='demo' RETURNING id, next_card_no-1 AS no)
		, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,'a cut call','backlog',$1 FROM n RETURNING id)
		, k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'done',true,'test',now() FROM c) SELECT id FROM c`, r.owner).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	r.calls[id] = lastCall
	if _, err := engine.Apply(r.ctx, r.eng, r.pool, contract.Command{ID: fmt.Sprint("cut-", id), Kind: "move", Card: id, ToStage: "build", By: contract.ActorID(r.owner), Role: "owner", Decider: true, Round: -1}); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *cutRig) wait(card int64) {
	r.t.Helper()
	var state string
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		r.pool.QueryRow(r.ctx, `SELECT state FROM ao.cards WHERE id=$1`, card).Scan(&state)
		if state == "blocked" {
			return
		}
	}
	r.t.Fatalf("card %d is %s, not blocked", card, state)
}

func (r *cutRig) page(path string) string {
	r.t.Helper()
	resp, err := r.http.Get(r.srv.URL + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		r.t.Fatalf("%s: %d", path, resp.StatusCode)
	}
	return html.UnescapeString(string(b))
}

// log has the collector store lines as the events of a run, and gives the stored texts.
func (r *cutRig) log(run int64, container string, lines []string) string {
	r.t.Helper()
	outbox := filepath.Join(r.runDir, container, "outbox")
	os.MkdirAll(outbox, 0o755)
	if err := os.WriteFile(filepath.Join(outbox, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.col.Once(r.ctx)
	var n int
	var stored string
	if err := r.pool.QueryRow(r.ctx, `SELECT count(*), coalesce(string_agg(text, E'\n' ORDER BY seq),'') FROM ao.log_lines WHERE run_id=$1`, run).Scan(&n, &stored); err != nil || n != len(lines) {
		r.t.Fatalf("%d of %d lines stored, %v", n, len(lines), err)
	}
	return stored
}

// shown is what a card that ended at a limit keeps and shows of its newest run; lines are stored first as that run's log.
func (r *cutRig) shown(card int64, lines []string) map[string]string {
	r.t.Helper()
	r.wait(card)
	var run int64
	var key, container, cardKey, record string
	if err := r.pool.QueryRow(r.ctx, `SELECT r.id, r.run_key, r.container_name, p.prefix||'-'||c.no, coalesce(r.limit_hit::text,'') FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 1`, card).Scan(&run, &key, &container, &cardKey, &record); err != nil {
		r.t.Fatal(err)
	}
	out := map[string]string{"limit record": record}
	if lines != nil {
		out["stored log"] = r.log(run, container, lines)
	}
	files, err := r.render.Render(r.ctx, contract.WakeSpec{RunKey: key})
	if err != nil {
		r.t.Fatal(err)
	}
	var msg struct{ Text string }
	json.Unmarshal(files["inbox/msg.json"], &msg)
	out["next run's first text"] = msg.Text
	out["run page"], out["card page"] = r.page(fmt.Sprint("/runs/", run)), r.page("/card/"+cardKey)
	for _, where := range []string{"limit record", "next run's first text", "run page", "card page"} {
		if !strings.Contains(out[where], "Bash") {
			r.t.Fatalf("%s does not quote the last call, so this test would prove nothing: %.200q", where, out[where])
		}
	}
	return out
}

// across gives the paddings that put the harness's cut at each place inside a secret of length n, when head characters stand before it.
func across(cutAt, head, n int) []int {
	var out []int
	for k := 1; k < n; k++ {
		out = append(out, cutAt-head-k)
	}
	return out
}

// inCommand is the number of characters before a command's text in a tool line's input ({"command":"...).
const inCommand = len(`{"command":"`)

// A1: the secrets a run is given, as environment and as a file, across every place of each cut of both harnesses.
func TestCutSecretTheRunWasGivenIsNotShown(t *testing.T) {
	values := []string{cutEnvToken, cutFileToken}
	r := newCutRig(t, values)
	var cards []int64
	var logs [][]string
	for _, h := range []string{"claude", "pi"} {
		var events []any
		for _, v := range values {
			for _, p := range across(200, inCommand, len(v)) {
				events = append(events, toolEvent(h, dots(p)+v+" tail"))
			}
			for _, p := range across(300, 0, len(v)) {
				events = append(events, textEvent(h, dots(p)+v+" tail"))
			}
			if h == "claude" {
				for _, p := range across(200, 0, len(v)) {
					events = append(events, failEvent(dots(p)+v+" gave no answer within 5s"))
				}
			}
		}
		lines := harness(t, h, 0, events...)
		for _, v := range values {
			last := harness(t, h, 0, toolEvent(h, dots(200-inCommand-20)+v))[0]
			cards, logs = append(cards, r.atLimit(lineText(t, last))), append(logs, lines)
		}
	}
	for i, card := range cards {
		for where, s := range r.shown(card, logs[i]) {
			noPiece(t, where, s, values...)
		}
	}
}

// A2: a value the broker holds and the harness does not, so only Paranoia can take what is left of it out; also one that starts with another held value.
func TestCutSecretOnlyTheBrokerKnowsIsNotShown(t *testing.T) {
	long := "Uy5Gd8Zr2Xw9LmB4tVn8YcHs3PdGf6JaUe1Ro"
	values := []string{long, cutLogin, cutPair}
	r := newCutRig(t, values)
	var cards []int64
	var logs [][]string
	for _, h := range []string{"claude", "pi"} {
		for _, length := range []int{200, 137} {
			var events []any
			for _, v := range []string{long, cutPair} {
				for _, p := range across(length, inCommand, len(v)) {
					events = append(events, toolEvent(h, dots(p)+v+" tail"))
				}
			}
			lines := harness(t, h, length, events...)
			for _, v := range []string{long, cutPair} {
				last := harness(t, h, length, toolEvent(h, dots(length-inCommand-24)+v+" tail"))[0]
				cards, logs = append(cards, r.atLimit(lineText(t, last))), append(logs, lines)
			}
		}
	}
	for i, card := range cards {
		for where, s := range r.shown(card, logs[i]) {
			if where != "stored log" { // a card run's stored log is cleaned when it is shown, by the broker
				noPiece(t, where, s, long, cutPair)
			}
		}
	}
}

// A3: in a session about a project the collector masks a token that is known by its shape alone, at every cut.
func TestCutSecretShapeIsNotStoredInAProjectSession(t *testing.T) {
	r := newCutRig(t, nil)
	befores := []string{"", "x-access-token:", "MY_", "?t%3D", "a\n"}
	var lines []string
	for _, h := range []string{"claude", "pi"} {
		var events []any
		for _, tok := range cutShapes {
			for _, before := range befores {
				n := len([]rune(before))
				for _, p := range across(200, inCommand+len(mustJSON(before)), len(tok)) {
					events = append(events, toolEvent(h, dots(p)+before+tok+" tail"))
				}
				for _, p := range across(300, n, len(tok)) {
					events = append(events, textEvent(h, dots(p)+before+tok+" tail"))
				}
				if h == "claude" {
					for _, p := range across(200, n, len(tok)) {
						events = append(events, failEvent(dots(p)+before+tok+" gave no answer within 5s"))
					}
				}
			}
		}
		lines = append(lines, harness(t, h, 0, events...)...)
	}
	for _, tok := range cutShapes { // the collector's own cut
		for _, p := range across(2000, 0, len(tok)) {
			b, _ := json.Marshal(map[string]string{"kind": "llm", "text": dots(p) + tok + " tail"})
			lines = append(lines, string(b))
		}
	}
	run, _, err := dbtest.InsertRun(r.ctx, r.pool, "cut-session", "rw", "", 950)
	if err != nil {
		t.Fatal(err)
	}
	var chat int64
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id) SELECT a.id, $1, (SELECT min(id) FROM ao.projects) FROM ao.agents a WHERE a.name='engineer' RETURNING id`, r.owner).Scan(&chat); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.runs SET kind='chat', chat_id=$2, card_id=NULL, node_id=NULL, stage_key=NULL WHERE id=$1`, run, chat); err != nil {
		t.Fatal(err)
	}
	var stored []string
	for i := 0; len(lines) > 0; i++ { // the collector reads a run's log in pieces
		n := min(len(lines), 100)
		outbox := filepath.Join(r.runDir, "cut-session", "outbox")
		os.MkdirAll(outbox, 0o755)
		f, err := os.OpenFile(filepath.Join(outbox, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(strings.Join(lines[:n], "\n") + "\n")
		f.Close()
		lines = lines[n:]
		r.col.Once(r.ctx)
	}
	rows, err := r.pool.Query(r.ctx, `SELECT text FROM ao.log_lines WHERE run_id=$1 ORDER BY seq`, run)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		rows.Scan(&s)
		stored = append(stored, s)
	}
	if len(stored) < 1000 {
		t.Fatalf("only %d lines stored", len(stored))
	}
	for _, tok := range cutShapes {
		noPiece(t, "the stored log", strings.Join(stored, "\n"), tok)
	}
}

// mustJSON is s as it stands inside a JSON string.
func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// A4: the call a limit record quotes, with a token of each shape whole and cut, with no broker: the app's own wiring masks the shapes.
func TestCutSecretShapeIsNotKeptInALimitRecord(t *testing.T) {
	r := newCutRig(t, nil)
	var cards []int64
	for _, tok := range cutShapes {
		for _, p := range []int{40, 200 - inCommand - 12} {
			cards = append(cards, r.atLimit(lineText(t, harness(t, "claude", 0, toolEvent("claude", dots(p)+tok+" tail"))[0])))
		}
	}
	for i, card := range cards {
		for where, s := range r.shown(card, nil) {
			noPiece(t, where, s, cutShapes[i/2])
		}
	}
}

// A5: text without a secret is stored and shown as it was, at a cut too.
func TestCutSecretLeavesOtherTextAlone(t *testing.T) {
	values := []string{cutEnvToken, cutFileToken, cutLogin, cutPair}
	r := newCutRig(t, values)
	endsAt := func(cutAt, head int, word string) string { return dots(cutAt-head-len(word)) + word + " and more" }
	var lines []string
	var last string
	for _, h := range []string{"claude", "pi"} {
		events := []any{toolEvent(h, "go test ./pkg/runlog/... # see https://"), textEvent(h, "The task-force is risk-free: desk-lamps, disk-usage, highs_lowest.")}
		for _, word := range []string{"task-force", "risk-free", "desk-lamps", "envto", "ghp_", "sk-"} {
			events = append(events, toolEvent(h, endsAt(200, inCommand, word)), textEvent(h, endsAt(300, 0, word)))
			if h == "claude" {
				events = append(events, failEvent(endsAt(200, 0, word)+" gave no answer within 5s"), failEvent(word))
			}
		}
		got := harness(t, h, 0, events...)
		lines = append(lines, got...)
		last = lineText(t, got[2])
	}
	for _, ok := range []string{"result ok", "result failed"} {
		b, _ := json.Marshal(map[string]string{"kind": "tool", "text": ok})
		lines = append(lines, string(b))
	}
	var want []string
	for _, l := range lines {
		want = append(want, lineText(t, l))
	}
	got := r.shown(r.atLimit(last), lines)
	if got["stored log"] != strings.Join(want, "\n") {
		t.Errorf("the stored log changed:\n%s", got["stored log"])
	}
	for _, text := range append(want, last) {
		if !strings.Contains(got["run page"], text) {
			t.Errorf("the run page does not show %q as it was", text)
		}
	}
	for _, where := range []string{"limit record", "run page", "card page", "next run's first text"} {
		s := got[where]
		if where == "limit record" {
			var h struct {
				LastCall string `json:"last_call"`
			}
			json.Unmarshal([]byte(s), &h)
			s = h.LastCall
		}
		if !strings.Contains(s, strings.Join(strings.Fields(last), " ")) || strings.Contains(s, "[redacted]") {
			t.Errorf("%s changed the last call %q: %.300q", where, last, s)
		}
	}
}
