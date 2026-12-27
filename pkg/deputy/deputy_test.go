package deputy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// agent is the launcher of a check: on Start the "deputy-owner" does what onStart says (records a verdict through its tool, or nothing), then its container has exited, or, while hold is
// open, is still running.
type agent struct {
	mu      sync.Mutex
	specs   []contract.WakeSpec
	onStart func(sp contract.WakeSpec)
	hold    chan struct{}
	exit    int    // how the container ended (12: the harness's "the model's limit")
	report  []byte // the harness's report, which names the limit when there is one
	lost    bool   // the container is gone
}

func (a *agent) Prepare(_ context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	return sp, nil
}
func (a *agent) Start(_ context.Context, sp contract.WakeSpec) error {
	a.mu.Lock()
	a.specs = append(a.specs, sp)
	a.mu.Unlock()
	if a.onStart != nil {
		a.onStart(sp)
	}
	return nil
}
func (a *agent) Inspect(context.Context, string) (contract.ContainerState, error) {
	if a.hold != nil {
		select {
		case <-a.hold:
		default:
			return contract.ContainerState{Exists: true, Status: "running"}, nil
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lost {
		return contract.ContainerState{}, nil
	}
	return contract.ContainerState{Exists: true, Status: "exited", ExitCode: a.exit, Report: a.report}, nil
}
func (a *agent) Stop(context.Context, string, time.Duration) error           { return nil }
func (a *agent) Remove(context.Context, string) error                        { return nil }
func (a *agent) Inventory(context.Context) ([]contract.ContainerInfo, error) { return nil, nil }

// observer is branch A's proxy log in tests: the hosts each run was seen to reach, and whether the log has been read past each run's window.
type observer struct {
	mu      sync.Mutex
	seen    map[int64]string
	covered map[int64]bool
}

func (o *observer) Observed(_ context.Context, run int64, host string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.seen[run] == host, nil
}

func (o *observer) Covered(_ context.Context, run int64) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.covered[run], nil
}

func (o *observer) set(run int64, host string, covered bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if host != "" {
		o.seen[run] = host
	}
	o.covered[run] = covered
}

type fixture struct {
	pool   *pgxpool.Pool
	checks *deputy.Checks
	alerts *deputy.MemAlerts
	obs    *observer
	tools  *tools.Server
	agent  *agent
}

// newFixture is a seeded database with the claude harness, pinned env images, and the demo project's card 41 in Done, whose last run has the product's own record of its changed files.
func newFixture(t *testing.T) *fixture {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool) // the deputy-owner on an OAuth model (the owner's config)
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(d, "manifest.json"), []byte(`{"name":"claude","version":"1","auth":["anthropic_oauth","anthropic_key"]}`), 0o644)
	if _, _, _, err := seed.InstallHarness(ctx, pool, d, true, true); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.env_versions SET image_digest='sha256:test' WHERE image_digest IS NULL`)
	f := &fixture{pool: pool, alerts: &deputy.MemAlerts{}, agent: &agent{}, obs: &observer{seen: map[int64]string{}, covered: map[int64]bool{}}}
	f.doneCard(t, 41, "now()")
	f.checks = &deputy.Checks{DB: pool, R: &chat.Runner{DB: pool, L: f.agent, RunDir: t.TempDir(), Instance: "t-chat", Poll: 10 * time.Millisecond}, Alerts: f.alerts, Observer: f.obs}
	f.tools = tools.New(tools.Deps{DB: pool, Cards: &store.Cards{DB: pool}, Checks: f.checks, Alerts: f.alerts}, "tok")
	return f
}

// doneCard makes card no of the demo project, Done at doneAt, with a step run that has a branch_diff evidence row.
func (f *fixture) doneCard(t *testing.T, no int, doneAt string) {
	ctx := context.Background()
	x := func(sql string, a ...any) {
		if _, err := f.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.cards(project_id,no,title,stage_key,state,placement_seq,done_at,created_by) SELECT id,$1,'The contact page shows the new phone number','done','done',2,`+doneAt+`,(SELECT id FROM ao.actors WHERE name='system') FROM ao.projects WHERE slug='demo'`, no)
	x(`INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT 'step:'||$1::int::text,'step',c.project_id,c.id,a.id,'n3','build',1,'work','ok','rw',a.current_version_id,(SELECT id FROM ao.workflow_versions LIMIT 1),(SELECT id FROM ao.env_versions LIMIT 1),'sha256:x',
		(SELECT id FROM ao.harness_versions LIMIT 1),(SELECT id FROM ao.providers ORDER BY id LIMIT 1),'fake-model','low','step-'||$1::int::text
		FROM ao.agents a, ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE a.name='engineer' AND p.slug='demo' AND c.no=$1::int`, no)
	x(`INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT r.card_id, r.id, 'branch_diff', 'changed files', 'diff --git a/contact.html b/contact.html', (SELECT id FROM ao.actors WHERE name='system') FROM ao.runs r WHERE r.run_key='step:'||$1::int::text`, no)
	// the card's branch was merged: a done publish after the record of its change
	x(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id,started_at) SELECT 'k:publish:'||$1::int::text,'publish','verify_first','done',project_id,id,now()+interval '1 second' FROM ao.cards WHERE no=$1::int AND project_id=(SELECT id FROM ao.projects WHERE slug='demo')`, no)
}

func (f *fixture) key() string { return f.keyOf(41) }

func (f *fixture) keyOf(no int) string {
	var k string
	f.pool.QueryRow(context.Background(), `SELECT p.prefix||'-'||$1::int::text FROM ao.projects p WHERE slug='demo'`, no).Scan(&k)
	return k
}

func (f *fixture) runOf(runKey string) int64 {
	var id int64
	f.pool.QueryRow(context.Background(), `SELECT id FROM ao.runs WHERE run_key=$1`, runKey).Scan(&id)
	return id
}

// read is the broker's ao.tool_calls row of the run's get_card call on the card (the gateway writes it; tests call the server directly).
func (f *fixture) read(t *testing.T, sp contract.WakeSpec, key string) {
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, is_error, args_redacted) VALUES ($1,'deputy_tools','get_card','read',true,'ok',false,$2)`,
		f.runOf(sp.RunKey), `{"card":"`+key+`"}`); err != nil {
		t.Error(err)
	}
}

// submit is the check run's verdict as its typed result: the row the broker's submit_result writes (TestACardlessReadOnlyRunRecordsItsResultOnItsRow, pkg/broker), which the
// walled launcher reads back when the run ends. The fake launcher has no broker, so the "agent" writes the row itself.
func (f *fixture) submit(sp contract.WakeSpec, verdict string) {
	f.pool.Exec(context.Background(), `UPDATE ao.runs SET result=$2 WHERE run_key=$1 AND status IN ('starting','running')`, sp.RunKey,
		`{"verdict":"`+verdict+`","summary":"Opened the contact page; the new number shows.","ruled_out":["GET / 200"]}`)
}

// record is record_check called by the run of the spec, through the server (CallerOf binds it).
func (f *fixture) record(sp contract.WakeSpec, key, verdict string) (string, error) {
	return f.tools.Call(context.Background(), f.runOf(sp.RunKey), "record_check", `{"card":"`+key+`","verdict":"`+verdict+`","summary":"Opened the contact page; the new number shows.","evidence":"GET / 200"}`)
}

func (f *fixture) latest(key string) (verdict, summary string, attempt int) {
	f.pool.QueryRow(context.Background(), `SELECT coalesce(d.verdict,''), d.summary, d.attempt FROM ao.deputy_check_latest d JOIN ao.cards c ON c.id=d.card_id JOIN ao.projects p ON p.id=c.project_id
		WHERE p.prefix||'-'||c.no=$1`, key).Scan(&verdict, &summary, &attempt)
	return
}

func (f *fixture) owner() int64 {
	var id int64
	f.pool.QueryRow(context.Background(), `SELECT id FROM ao.actors WHERE name<>'system' AND kind<>'system' ORDER BY id LIMIT 1`).Scan(&id)
	if id == 0 {
		f.pool.QueryRow(context.Background(), `INSERT INTO ao.actors(kind,name) VALUES ('human','owner-t') RETURNING id`).Scan(&id)
	}
	return id
}

// Done check (D7): a card that reached Done gets ONE deputy-owner run per (card, placement), however often the watcher ticks and even when Check now races it; the run has no card,
// the check row links it. Design fn-projenv Q1 (a): the run is read-only, in the card's project env, and its typed result is the verdict that lands on the card, attributed to the
// deputy-owner (red before commit 6: the result was ignored and the check was cannot_check). A files project's pass rests on the product's branch_diff.
func TestTwoTicksStartOneCheck(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.agent.onStart = func(sp contract.WakeSpec) {
		f.read(t, sp, key)
		f.submit(sp, "pass")
	}
	n1, err := f.checks.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.checks.Wait()
	n2, _ := f.checks.Tick(ctx)
	queued, _ := f.checks.Queue(ctx, key, f.owner())
	f.checks.Wait()
	if n1 != 1 || n2 != 0 || queued {
		t.Fatalf("ticks started %d then %d, Check now after a pass queued %v; want 1, 0, false", n1, n2, queued)
	}
	var runs, checks int
	var runKey, verdict, actor, mode string
	var card *int64
	var env, demoEnv int64
	f.pool.QueryRow(ctx, `SELECT count(*) OVER (), run_key, card_id, mode, env_version_id FROM ao.runs WHERE kind='check'`).Scan(&runs, &runKey, &card, &mode, &env)
	f.pool.QueryRow(ctx, `SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug='demo'`).Scan(&demoEnv)
	f.pool.QueryRow(ctx, `SELECT count(*) OVER (), verdict FROM ao.deputy_checks d JOIN ao.runs r ON r.id=d.run_id`).Scan(&checks, &verdict)
	f.pool.QueryRow(ctx, `SELECT a.name FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='deputy.check'`).Scan(&actor)
	if runs != 1 || checks != 1 || card != nil || mode != "ro" || env != demoEnv || !strings.HasPrefix(runKey, "deputy-check:") || !strings.HasSuffix(runKey, ":p2:a1") {
		t.Fatalf("runs %d (%s, card %v, mode %s, env version %d; demo's %d), checks %d", runs, runKey, card, mode, env, demoEnv, checks)
	}
	if verdict != "pass" || actor != "deputy-owner" {
		t.Errorf("verdict %q by %q", verdict, actor)
	}
	if l, _ := f.alerts.List(ctx); len(l) != 0 {
		t.Errorf("a pass raised %v", l)
	}
}

// A check that ends without a verdict is cannot_check, in words, with an alert; so is a result whose word is not a verdict. A recorded verdict never changes: the same run cannot
// record again, and a fail -> pass is a new attempt (Check again: a new run with its own key), while history keeps both.
func TestARecordedVerdictIsImmutableAndANewLookIsANewAttempt(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	var first contract.WakeSpec
	f.agent.onStart = func(sp contract.WakeSpec) {
		first = sp
		f.submit(sp, "fail")
	}
	f.checks.Tick(ctx)
	f.checks.Wait()
	if v, _, a := f.latest(key); v != "fail" || a != 1 {
		t.Fatalf("attempt 1: %s %d", v, a)
	}
	if _, err := f.checks.Record(ctx, deputy.Caller{RunID: f.runOf(first.RunKey), Kind: "check"}, key, "pass", "again", ""); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("the run changed its recorded verdict: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE ao.deputy_checks SET verdict='pass'`); err == nil {
		t.Error("the table let a recorded verdict change")
	}
	f.agent.onStart = func(sp contract.WakeSpec) {
		if sp.RunKey == first.RunKey || !strings.HasSuffix(sp.RunKey, ":a2") {
			t.Errorf("attempt 2 runs under %s (attempt 1: %s)", sp.RunKey, first.RunKey)
		}
		f.read(t, sp, key)
		f.submit(sp, "pass")
	}
	if ok, err := f.checks.Queue(ctx, key, f.owner()); !ok || err != nil {
		t.Fatalf("Check again after a fail: %v %v", ok, err)
	}
	f.checks.Tick(ctx)
	f.checks.Wait()
	var n int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.deputy_checks`).Scan(&n)
	if v, _, a := f.latest(key); v != "pass" || a != 2 || n != 2 {
		t.Fatalf("after Check again: %s attempt %d, %d attempts kept", v, a, n)
	}
	// a run that records nothing: cannot_check in words, alert raised
	f.doneCard(t, 42, "now()")
	f.agent.onStart = nil
	f.checks.Tick(ctx)
	f.checks.Wait()
	v, sum, _ := f.latest(f.keyOf(42))
	if l, _ := f.alerts.List(ctx); v != "cannot_check" || !strings.Contains(sum, "without recording a verdict") || len(l) == 0 {
		t.Fatalf("no verdict: %q (%q), alerts %+v", v, sum, l)
	}
	// a result whose word is not a verdict (a reviewer's "approve"): cannot_check, saying why
	f.doneCard(t, 43, "now()")
	f.agent.onStart = func(sp contract.WakeSpec) { f.submit(sp, "approve") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	if v, sum, _ := f.latest(f.keyOf(43)); v != "cannot_check" || !strings.Contains(sum, "not recorded as a verdict") || !strings.Contains(sum, "pass, fail, cannot_check") {
		t.Fatalf("a result that is not a verdict: %q (%q)", v, sum)
	}
}

// B1 fix 1: record_check is bound to the calling run: a check run records its own card only, a run that is not the deputy-owner's own card-less run is refused, a card that is not
// Done is refused, and a chat turn records a new attempt marked "from chat", which cannot set pass on its own.
func TestRecordIsBoundToTheCallingRun(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.doneCard(t, 42, "now()")
	other := f.keyOf(42)
	f.agent.onStart = func(sp contract.WakeSpec) {
		target := other
		var checks string
		f.pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.deputy_checks d JOIN ao.cards c ON c.id=d.card_id JOIN ao.projects p ON p.id=c.project_id WHERE d.run_id=$1`, f.runOf(sp.RunKey)).Scan(&checks)
		if checks == other {
			target = key
		}
		if _, err := f.record(sp, target, "fail"); err == nil || !strings.Contains(err.Error(), "checks "+checks) {
			t.Errorf("a check run of %s recorded on %s: %v", checks, target, err)
		}
	}
	f.checks.Tick(ctx)
	f.checks.Wait()
	// a card run is refused by every tool
	cardRunID, _, err := dbtest.InsertRun(ctx, f.pool, "card:eng:9", "rw", "", 79)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"list_cards", "record_check"} {
		if _, err := f.tools.Call(ctx, cardRunID, tool, `{"card":"`+key+`","verdict":"pass","summary":"x"}`); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s from a card run: %v", tool, err)
		}
	}
	if _, err := f.tools.Call(ctx, 0, "list_cards", `{}`); err == nil {
		t.Error("a call that names no run was served")
	}
	// chat: a pass is refused in words; a fail is stored, marked from chat; a card not Done is refused
	r := f.checks.R
	chatID, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m1", Agent: deputy.Agent, Mode: "rw"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,state,placement_seq,created_by) SELECT id,43,'open','build','idle',3,(SELECT id FROM ao.actors WHERE name='system') FROM ao.projects WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tools.Call(ctx, chatID, "record_check", `{"card":"`+f.keyOf(43)+`","verdict":"fail","summary":"x"}`); err == nil || !strings.Contains(err.Error(), "not Done") {
		t.Errorf("a card that is not Done took a verdict: %v", err)
	}
	if _, err := f.tools.Call(ctx, chatID, "record_check", `{"card":"`+key+`","verdict":"pass","summary":"Read the diff."}`); err == nil || !strings.Contains(err.Error(), "not recorded from chat") {
		t.Errorf("a pass from chat: %v", err)
	}
	if out, err := f.tools.Call(ctx, chatID, "record_check", `{"card":"`+key+`","verdict":"fail","summary":"The diff misses the footer."}`); err != nil {
		t.Fatal(out, err)
	}
	var fromChat bool
	f.pool.QueryRow(ctx, `SELECT from_chat FROM ao.deputy_check_latest d WHERE d.run_id=$1`, chatID).Scan(&fromChat)
	if v, sum, _ := f.latest(key); v != "fail" || !fromChat || !strings.Contains(sum, "From chat") {
		t.Errorf("chat record: %s %q from_chat %v", v, sum, fromChat)
	}
	// chat may start a check run instead; a check run may not
	if out, err := f.tools.Call(ctx, chatID, "start_check", `{"card":"`+key+`"}`); err != nil || !strings.Contains(out, "Queued") {
		t.Errorf("start_check from chat: %q %v", out, err)
	}
}

// B1 fix2 item 1: for a web project a check run's pass is a claim (pending, "DO checking"), settled only after the run has ended and the proxy log has been read past its window:
// pass when the request to the project's host was observed, else cannot_check in words; a log never read in time is cannot_check too. No alert while pending.
func TestAWebPassIsPendingUntilTheProxyLogIsRead(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.checks.ClaimWait = time.Hour
	f.pool.Exec(ctx, `UPDATE ao.projects SET evidence='{"kind":"web","url":"https://site.test/"}' WHERE slug='demo'`)
	f.pool.Exec(ctx, `UPDATE ao.env_versions ev SET browser=true, egress='[{"host":"site.test","allowed_in":"ro"}]' FROM ao.projects p WHERE p.slug='demo' AND ev.id=(SELECT current_version_id FROM ao.envs WHERE project_id=p.id)`)
	var run1 int64
	f.agent.onStart = func(sp contract.WakeSpec) {
		run1 = f.runOf(sp.RunKey)
		f.submit(sp, "pass")
	}
	f.checks.Tick(ctx)
	f.checks.Wait()
	var claim string
	f.pool.QueryRow(ctx, `SELECT coalesce(claim,'') FROM ao.deputy_check_latest`).Scan(&claim)
	if v, _, _ := f.latest(key); v != "" || claim != "pass" {
		t.Fatalf("after the run ended, before the log was read: verdict %q claim %q (want none, pass)", v, claim)
	}
	if l, _ := f.alerts.List(ctx); len(l) != 0 {
		t.Errorf("a pending claim raised %v", l)
	}
	f.checks.Tick(ctx) // not covered yet: still pending
	if v, _, _ := f.latest(key); v != "" {
		t.Fatalf("settled before the log was read: %s", v)
	}
	f.obs.set(run1, "site.test", true)
	f.checks.Tick(ctx)
	if v, _, a := f.latest(key); v != "pass" || a != 1 {
		t.Fatalf("observed: %s attempt %d", v, a)
	}
	// a second card: its run claimed pass, the log was read, no request seen
	f.doneCard(t, 42, "now()")
	var run2 int64
	f.agent.onStart = func(sp contract.WakeSpec) { run2 = f.runOf(sp.RunKey); f.submit(sp, "pass") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	f.obs.set(run2, "", true)
	f.checks.Tick(ctx)
	if v, sum, _ := f.latest(f.keyOf(42)); v != "cannot_check" || !strings.Contains(sum, "no observed request to site.test from this check run") {
		t.Fatalf("covered, unseen: %s %q", v, sum)
	}
	// a third: the log is never read in time
	f.doneCard(t, 43, "now()")
	f.agent.onStart = func(sp contract.WakeSpec) { f.submit(sp, "pass") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	f.checks.ClaimWait = time.Nanosecond
	f.checks.Tick(ctx)
	if v, sum, _ := f.latest(f.keyOf(43)); v != "cannot_check" || !strings.Contains(sum, "was not read within") {
		t.Fatalf("overdue: %s %q", v, sum)
	}
}

// B1 fix2 item 2: a files pass rests on the check run's own get_card of that card after the card's last changed files were recorded; without it, or with a read from before them,
// it is cannot_check in words.
func TestAFilesPassRestsOnTheRunsOwnReading(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.agent.onStart = func(sp contract.WakeSpec) { f.submit(sp, "pass") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	if v, sum, _ := f.latest(key); v != "cannot_check" || !strings.Contains(sum, "did not read the card (get_card)") {
		t.Fatalf("a pass with no reading: %s %q", v, sum)
	}
	// a read of the card before its changed files were recorded does not count
	f.agent.onStart = func(sp contract.WakeSpec) {
		f.read(t, sp, key)
		f.pool.Exec(ctx, `UPDATE ao.tool_calls SET at=now()-interval '1 hour' WHERE tool='get_card'`)
		f.submit(sp, "pass")
	}
	f.checks.Queue(ctx, key, f.owner())
	f.checks.Tick(ctx)
	f.checks.Wait()
	if v, _, a := f.latest(key); v != "cannot_check" || a != 2 {
		t.Fatalf("a stale reading: %s attempt %d", v, a)
	}
	// another card's read does not count either; the card's own read does
	f.agent.onStart = func(sp contract.WakeSpec) { f.read(t, sp, f.keyOf(99)); f.read(t, sp, key); f.submit(sp, "pass") }
	f.checks.Queue(ctx, key, f.owner())
	f.checks.Tick(ctx)
	f.checks.Wait()
	if v, _, a := f.latest(key); v != "pass" || a != 3 {
		t.Fatalf("the run's own reading: %s attempt %d", v, a)
	}
}

// PAR-41: list_cards leaves closed cards out unless asked, and get_card says why a card is closed.
func TestTheToolsSayWhatIsClosed(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	cards := &store.Cards{DB: f.pool, Files: t.TempDir()}
	key, err := cards.CreateCard(ctx, store.NewCard{Project: "demo", Title: "not wanted", By: contract.ActorID(f.owner())})
	if err != nil {
		t.Fatal(err)
	}
	if err := cards.Close(ctx, key, "unwanted", "", "asked twice", contract.ActorID(f.owner()), "owner"); err != nil {
		t.Fatal(err)
	}
	chatID, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m1", Agent: deputy.Agent, Mode: "rw"})
	if err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]int{`{"project":"demo"}`: 0, `{"project":"demo","closed":true}`: 1} {
		list, err := f.tools.Call(ctx, chatID, "list_cards", args)
		if err != nil || strings.Count(compactJSON(list), `"Key":"`+key+`"`) != want {
			t.Errorf("list_cards %s: %v %s", args, err, list)
		}
	}
	card, err := f.tools.Call(ctx, chatID, "get_card", `{"card":"`+key+`"}`)
	if err != nil || !strings.Contains(compactJSON(card), `"Closed":"no longer wanted, by `) || !strings.Contains(card, "asked twice") {
		t.Errorf("get_card: %v %s", err, card)
	}
}

// B1 fix2 item 3: the tools read the newest attempt: list_cards one row per card, get_card the latest attempt's verdict.
func TestTheToolsReadTheLatestAttempt(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.agent.onStart = func(sp contract.WakeSpec) { f.submit(sp, "fail") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	f.agent.onStart = func(sp contract.WakeSpec) { f.read(t, sp, key); f.submit(sp, "pass") }
	f.checks.Queue(ctx, key, f.owner())
	f.checks.Tick(ctx)
	f.checks.Wait()
	chatID, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m1", Agent: deputy.Agent, Mode: "rw"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := f.tools.Call(ctx, chatID, "list_cards", `{"project":"demo"}`)
	list = compactJSON(list)
	if err != nil || strings.Count(list, `"Key":"`+key+`"`) != 1 || !strings.Contains(list, `"Check":"pass"`) {
		t.Errorf("list_cards: %v %s", err, list)
	}
	card, err := f.tools.Call(ctx, chatID, "get_card", `{"card":"`+key+`"}`)
	card = compactJSON(card)
	if err != nil || !strings.Contains(card, `"verdict":"pass"`) || !strings.Contains(card, `"attempt":2`) {
		t.Errorf("get_card: %v %s", err, card)
	}
}

// B1 fix 6: a check whose env is not fit is cannot_check up front, with words and no run: a web project's env without the browser, or without the host for a read-only run (the
// check runs ro, so a host allowed in rw only does not count).
func TestACheckEnvThatIsNotFitIsCannotCheckUpFront(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.pool.Exec(ctx, `UPDATE ao.projects SET evidence='{"kind":"web","url":"https://site.test/"}' WHERE slug='demo'`)
	f.pool.Exec(ctx, `UPDATE ao.env_versions ev SET egress='[{"host":"site.test","allowed_in":"rw"}]' FROM ao.projects p WHERE p.slug='demo' AND ev.id=(SELECT current_version_id FROM ao.envs WHERE project_id=p.id)`)
	if n, _ := f.checks.Tick(ctx); n != 0 {
		t.Fatalf("a check started in an unfit env")
	}
	v, sum, _ := f.latest(key)
	if v != "cannot_check" || !strings.Contains(sum, "no browser") || !strings.Contains(sum, "read-only run reach the project's host \"site.test\"") || len(f.agent.specs) != 0 {
		t.Fatalf("%s %q, started %d", v, sum, len(f.agent.specs))
	}
}

// B1 fix 4: a check whose run a restart lost becomes cannot_check at start, with an alert; Check now starts a new attempt.
func TestARestartMidCheckIsCannotCheckAndCheckNowRetries(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.agent.hold = make(chan struct{})
	bg, cancel := context.WithCancel(ctx)
	if n, _ := f.checks.Tick(bg); n != 1 {
		t.Fatal("no check started")
	}
	cancel() // the request that started it ends: the check goes on
	time.Sleep(50 * time.Millisecond)
	var status string
	f.pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE kind='check'`).Scan(&status)
	if status != "running" {
		t.Fatalf("the check run is %s after its request ended", status)
	}
	done := make(chan struct{})
	go func() { f.checks.Stop(); close(done) }() // the app stops while the check runs
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not end the follow of the check in flight")
	}
	if _, err := f.checks.R.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := f.checks.Recover(ctx); n != 1 || err != nil {
		t.Fatalf("recover %d %v", n, err)
	}
	v, sum, _ := f.latest(key)
	if l, _ := f.alerts.List(ctx); v != "cannot_check" || !strings.Contains(sum, "lost") || len(l) != 1 {
		t.Fatalf("after restart: %s %q alerts %v", v, sum, l)
	}
	close(f.agent.hold)
	if ok, err := f.checks.Queue(ctx, key, f.owner()); !ok || err != nil {
		t.Fatalf("Check now after a lost check: %v %v", ok, err)
	}
	// a check run that gave its result and ended while the app was down: Recover records the result as its verdict
	f.doneCard(t, 42, "now()")
	f.agent.hold = make(chan struct{})
	var uid42 string
	f.pool.QueryRow(ctx, `SELECT c.uid::text FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, f.keyOf(42)).Scan(&uid42)
	gave := make(chan struct{})
	f.agent.onStart = func(sp contract.WakeSpec) { // the tick also starts the Check now queued above; the run this part is about is card 42's
		f.read(t, sp, f.keyOf(42))
		f.submit(sp, "fail")
		if sp.CardUID == "check-"+uid42 {
			close(gave)
		}
	}
	f.checks = &deputy.Checks{DB: f.pool, R: f.checks.R, Alerts: f.alerts, Observer: f.obs}
	f.checks.Tick(ctx)
	select { // card 42's run has started and given its result before the app stops; waited for, not polled for a fixed time
	case <-gave:
	case <-time.After(60 * time.Second):
		t.Fatal("card 42's check run did not start and give its result within 60 s")
	}
	f.checks.Stop()
	f.pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now() WHERE kind='check' AND status IN ('starting','running')`)
	close(f.agent.hold)
	if _, err := f.checks.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if v, sm, _ := f.latest(f.keyOf(42)); v != "fail" {
		t.Errorf("a result given before a restart: %q %q, want its verdict fail", v, sm)
	}
}

// B1 fix 7: at most two checks in flight; the watcher checks only cards done since the checks were installed, older ones wait for Check all.
func TestAtMostTwoChecksAndOldCardsWaitForCheckAll(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.doneCard(t, 42, "now()")
	f.doneCard(t, 43, "now()")
	f.doneCard(t, 44, "now()-interval '30 days'")
	f.agent.hold = make(chan struct{})
	defer func() { close(f.agent.hold); f.checks.Wait() }()
	if n, _ := f.checks.Tick(ctx); n != 2 {
		t.Fatalf("first tick started %d, want 2 (the cap)", n)
	}
	if n, _ := f.checks.Tick(ctx); n != 0 {
		t.Fatalf("a tick at the cap started %d", n)
	}
	var queued int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.deputy_checks WHERE run_id IS NULL AND verdict IS NULL`).Scan(&queued)
	all, _ := f.checks.Awaiting(ctx, false)
	if queued != 1 || len(all) != 1 || all[0] != f.keyOf(44) {
		t.Fatalf("queued %d (want the third new card), awaiting Check all %v (want the old card)", queued, all)
	}
}

// allow_unattended_oauth off (decision D5's GUI setting): the watcher starts nothing on the deputy-owner's OAuth provider and the card waits; Check now (the owner) still runs it.
func TestUnattendedOffWaitsForCheckNow(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.pool.Exec(ctx, `UPDATE ao.settings SET value='false' WHERE key=$1`, deputy.Setting)
	if n, err := f.checks.Tick(ctx); n != 0 || err != nil {
		t.Fatalf("the watcher started %d with the setting off (%v)", n, err)
	}
	if aw, _ := f.checks.Awaiting(ctx, false); len(aw) != 1 {
		t.Fatalf("awaiting %v", aw)
	}
	if ok, err := f.checks.Queue(ctx, f.key(), f.owner()); !ok || err != nil {
		t.Fatalf("Check now: %v %v", ok, err)
	}
	if n, _ := f.checks.Tick(ctx); n != 1 {
		t.Fatalf("the owner's check did not start")
	}
	f.checks.Wait()
}

// A2.1: with the setting off, "not OAuth" is read from the deputy-owner's provider; a lookup that fails or finds nothing is an error and false, never "not OAuth" (it started checks on a
// subscription nobody allowed).
func TestUnattendedFailsClosedWhenTheProviderLookupDoes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.pool.Exec(ctx, `UPDATE ao.settings SET value='false' WHERE key=$1`, deputy.Setting)
	if ok, err := f.checks.Unattended(ctx); ok || err != nil {
		t.Fatalf("on OAuth with the setting off: %v %v, want false, nil", ok, err)
	}
	f.pool.Exec(ctx, `UPDATE ao.agents SET name='moved' WHERE name=$1`, deputy.Agent)
	if ok, err := f.checks.Unattended(ctx); ok || err == nil {
		t.Fatalf("no deputy-owner row: %v %v, want false and an error", ok, err)
	}
	f.pool.Exec(ctx, `UPDATE ao.agents SET name=$1 WHERE name='moved'`, deputy.Agent)
	if _, err := f.pool.Exec(ctx, `ALTER TABLE ao.providers RENAME COLUMN auth TO auth_gone`); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.checks.Unattended(ctx); ok || err == nil {
		t.Fatalf("a failing lookup: %v %v, want false and an error", ok, err)
	}
}

// B1 fix 5, fence: the deputy-owner's tools are granted by the agent, not by the env: its own card-less runs get them (a chat in the system env, a check in its card's project env),
// and a card run does not, even one placed in an env that lists the server. The server refuses such a run too (TestRecordIsBoundToTheCallingRun).
func TestTheDeputyToolsReachOnlyTheDeputysCardlessRuns(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r := f.checks.R
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m1", Agent: deputy.Agent, Mode: "ro"}); err != nil {
		t.Fatal(err)
	}
	var demo int64
	f.pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&demo)
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "check", RunKey: "deputy-check:x:p1:a1", Agent: deputy.Agent, Project: demo, Mode: "ro"}); err != nil {
		t.Fatal(err)
	}
	// a card run placed in deputy-ops, whose env lists the server (as an owner might in the GUI)
	f.pool.Exec(ctx, `UPDATE ao.env_versions ev SET mcp_server_ids=mcp_server_ids||(SELECT id FROM ao.mcp_servers WHERE name='deputy_tools') FROM ao.envs e WHERE e.name='deputy-ops' AND ev.id=e.current_version_id`)
	if _, _, err := dbtest.InsertRun(ctx, f.pool, "card:eng:1", "rw", "", 78); err != nil {
		t.Fatal(err)
	}
	f.pool.Exec(ctx, `UPDATE ao.runs SET env_version_id=(SELECT current_version_id FROM ao.envs WHERE name='deputy-ops') WHERE run_key='card:eng:1'`)
	has := func(runKey string) bool {
		g, err := broker.BuildGrant(ctx, f.pool, runKey)
		if err != nil {
			t.Fatalf("%s: %v", runKey, err)
		}
		for _, s := range g.Servers {
			if s.Name == "deputy_tools" {
				return s.Cred != nil && s.Cred.Name == "deputy-tools-token"
			}
		}
		return false
	}
	if !has("chat:1:m1") || !has("deputy-check:x:p1:a1") || has("card:eng:1") {
		t.Errorf("deputy_tools in the grant: chat %v, check %v, card run in deputy-ops %v; want true, true, false", has("chat:1:m1"), has("deputy-check:x:p1:a1"), has("card:eng:1"))
	}
	var class string
	f.pool.QueryRow(ctx, `SELECT t.class FROM ao.mcp_tools t JOIN ao.mcp_servers s ON s.id=t.server_id WHERE s.name='deputy_tools' AND t.name='record_check'`).Scan(&class)
	if class != "write" {
		t.Errorf("record_check is classed %q, want write", class)
	}
}

// B1 fix2 item 5, on project envs: a project with no environment gets no queued check and no per-card alert: one alert for the project, with the one line, resolved once it has one
// again; Check now on its card is refused with the same words.
func TestAProjectWithNoEnvIsOneAlertPerProject(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.doneCard(t, 42, "now()")
	env := dbtest.UnownEnvs(t, ctx, f.pool, "p.slug='demo'")[0] // a state the data refuses (0705); the alert stays the defence
	f.checks.Tick(ctx)
	f.checks.Tick(ctx)
	var rows int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.deputy_checks`).Scan(&rows)
	l, _ := f.alerts.List(ctx)
	if env == 0 || rows != 0 || len(l) != 1 || l[0].Key != deputy.SlotAlertKey("demo") || !strings.Contains(l[0].Text, deputy.OffLine("demo")) || len(f.agent.specs) != 0 {
		t.Fatalf("env %d, checks %d, alerts %+v, started %d; want 0, one for the project, 0", env, rows, l, len(f.agent.specs))
	}
	if _, err := f.checks.Queue(ctx, f.key(), f.owner()); err == nil || !strings.Contains(err.Error(), "Done checks are off for demo") {
		t.Errorf("Check now with no env: %v", err)
	}
	if off, _ := f.checks.SlotsOff(ctx); len(off) != 1 || off[0] != "demo" {
		t.Errorf("off: %v", off)
	}
	f.pool.Exec(ctx, `UPDATE ao.envs SET kind='project', project_id=(SELECT id FROM ao.projects WHERE slug='demo') WHERE id=$1`, env)
	f.agent.hold = make(chan struct{})
	defer func() { close(f.agent.hold); f.checks.Wait() }()
	if n, _ := f.checks.Tick(ctx); n != 2 {
		t.Errorf("after the env is back, started %d, want 2", n)
	}
	l, _ = f.alerts.List(ctx)
	for _, a := range l {
		if a.Key == deputy.SlotAlertKey("demo") && a.Open() {
			t.Errorf("the project's alert stays open after it has an env again: %+v", a)
		}
	}
}

// compactJSON drops the indentation the tools answer with, so a test can match "k":"v".
func compactJSON(s string) string {
	var b bytes.Buffer
	if json.Compact(&b, []byte(s)) != nil {
		return s
	}
	return b.String()
}

// Real run 4 (problem 5): a Done check on a harness that could not look (the fake) said "Recorded as pass by the deputy-owner; stored as cannot_check", which contradicts itself. One plain sentence: the
// pass is not confirmed, why, and what was stored.
func TestAPassTheProductCannotConfirmIsSaidInOneConsistentSentence(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.agent.onStart = func(sp contract.WakeSpec) { f.submit(sp, "pass") } // it reads nothing: the product has no reading to rest the pass on
	f.checks.Tick(ctx)
	f.checks.Wait()
	v, sum, _ := f.latest(key)
	if v != "cannot_check" || strings.Contains(sum, "Recorded as pass") || !strings.Contains(sum, "The deputy-owner reported pass, but the product could not confirm it") || !strings.Contains(sum, "Stored as cannot_check, not pass.") {
		t.Errorf("the check says: %q %q", v, sum)
	}
}

// Bundle U item 1: a code-only (files) project's check run is told, in its own brief, that get_card is its look (no checkout and no repository host by design), and get_card shows the
// card's change as it was published even when the newest record of the branch is the empty "no change against main" one that a merge leaves.
func TestAFilesCheckIsToldGetCardIsItsLook(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	var msg string
	f.agent.onStart = func(sp contract.WakeSpec) { msg = sp.Message; f.read(t, sp, key); f.submit(sp, "pass") }
	f.checks.Tick(ctx)
	f.checks.Wait()
	if !strings.Contains(msg, "get_card") || !strings.Contains(msg, "no checkout") || !strings.Contains(msg, "not a reason for cannot_check") {
		t.Fatalf("a files check run's brief does not say get_card is its look: %q", msg)
	}
	if v, _, _ := f.latest(key); v != "pass" {
		t.Fatalf("a code-only card whose check read get_card: %s", v)
	}
}

func TestGetCardShowsTheChangeAsPublished(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	// after the publish the branch is main: the newest record says no change, the published change is what get_card shows
	var out string
	if _, err := f.pool.Exec(ctx, `UPDATE ao.runs r SET run_key='card:'||c.uid::text||':p2:build' FROM ao.cards c WHERE c.id=r.card_id AND r.run_key='step:41'`); err != nil {
		t.Fatal(err)
	}
	f.agent.onStart = func(sp contract.WakeSpec) {
		f.pool.Exec(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT r.card_id, r.id, 'branch_diff', 'changed files', 'The card''s branch card/X changes no file against main.', (SELECT id FROM ao.actors WHERE name='system') FROM ao.runs r WHERE r.card_id=(SELECT id FROM ao.cards WHERE no=41)`)
		var err error
		if out, err = f.tools.Call(ctx, f.runOf(sp.RunKey), "get_card", `{"card":"`+key+`"}`); err != nil {
			t.Error(err)
		}
	}
	f.checks.Tick(ctx)
	f.checks.Wait()
	var got struct{ Change string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || !strings.HasPrefix(got.Change, "diff --git a/contact.html") {
		t.Fatalf("get_card has no published change: %v", err)
	}
}

// passFor runs a check whose run reads the card and says pass, and returns what was recorded.
func (f *fixture) passFor(t *testing.T) (verdict, summary string) {
	t.Helper()
	key := f.key()
	f.agent.onStart = func(sp contract.WakeSpec) { f.read(t, sp, key); f.submit(sp, "pass") }
	f.checks.Tick(context.Background())
	f.checks.Wait()
	v, sum, _ := f.latest(key)
	return v, sum
}

func (f *fixture) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

// A files pass rests on a change that landed (evidence.PublishedChange): a card whose only record says its branch changes nothing against main is cannot_check, however it was read.
func TestAFilesPassNeedsAChangeThatLanded(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE ao.evidence SET body='The card''s branch card/X changes no file against main.' WHERE kind='branch_diff'`)
	if v, sum := f.passFor(t); v != "cannot_check" || !strings.Contains(sum, "no change") {
		t.Fatalf("a card with only a no-change record: %s %q", v, sum)
	}
}

// A diff that was never published (no done publish effect) is not a change that landed.
func TestAFilesPassNeedsThePublish(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `DELETE FROM ao.effects WHERE kind='publish'`)
	if v, sum := f.passFor(t); v != "cannot_check" || !strings.Contains(sum, "never published") {
		t.Fatalf("a diff with no done publish: %s %q", v, sum)
	}
	var out string
	var err error
	f.agent.onStart = func(sp contract.WakeSpec) {
		out, err = f.tools.Call(context.Background(), f.runOf(sp.RunKey), "get_card", `{"card":"`+f.key()+`"}`)
	}
	f.checks.Queue(context.Background(), f.key(), f.owner())
	f.checks.Tick(context.Background())
	f.checks.Wait()
	var got struct{ Change, ChangeNote string }
	if json.Unmarshal([]byte(out), &got) != nil || err != nil || got.Change != "" || !strings.Contains(got.ChangeNote, "never published") {
		t.Fatalf("get_card shows an unmerged diff as published: %v %q", err, out)
	}
}

// A change over the cut is shown cut, so no pass rests on a part of it.
func TestAFilesPassNeedsTheWholeChange(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `UPDATE ao.evidence SET body='diff --git a/x b/x'||repeat('+line'||chr(10), 4000) WHERE kind='branch_diff'`)
	if v, sum := f.passFor(t); v != "cannot_check" || !strings.Contains(sum, "cut") {
		t.Fatalf("a change over the cut: %s %q", v, sum)
	}
}

// A card run after the publish (the Live check) records its own branch_diff, the empty "no change against main" one, and is the card's last run: the change that landed is still
// the diff an earlier run recorded and the publish merged, so a check that read get_card passes (real run 5: the last card run came after Publish).
func TestAFilesCheckPassesWhenACardRunAfterThePublishRecordedNoChange(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `INSERT INTO ao.runs(run_key, kind, project_id, card_id, agent_id, node_id, stage_key, attempt, phase, status, mode, agent_version_id, workflow_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
		SELECT 'live:41','step',project_id,card_id,agent_id,node_id,stage_key,1,'work','ok','ro',agent_version_id,workflow_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,'live-41' FROM ao.runs WHERE run_key='step:41'`)
	f.exec(t, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by, created_at) SELECT card_id, id, 'branch_diff', 'changed files', 'The card''s branch card/X changes no file against main.', (SELECT id FROM ao.actors WHERE name='system'), now()+interval '2 seconds' FROM ao.runs WHERE run_key='live:41'`)
	if v, sum := f.passFor(t); v != "pass" {
		t.Fatalf("a published change followed by a Live-check run's empty record: %s %q", v, sum)
	}
}

func TestAChecksHistoryRowHoldsItsWholeSummary(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	summary := strings.Repeat("the number is old; ", 40) + "END-check"
	f.agent.onStart = func(sp contract.WakeSpec) {
		if _, err := f.tools.Call(ctx, f.runOf(sp.RunKey), "record_check", `{"card":"`+key+`","verdict":"fail","summary":"`+summary+`","evidence":"GET / 200"}`); err != nil {
			t.Error(err)
		}
		f.submit(sp, "fail")
	}
	f.checks.Tick(ctx)
	f.checks.Wait()
	var n int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action LIKE 'deputy.%' AND summary LIKE '%END-check'`).Scan(&n)
	if n != 1 {
		t.Errorf("the check's history row does not hold the whole summary")
	}
}

// PAR-187: while the deputy-owner's provider is held no check starts, and the queued one starts after.
func TestACheckWaitsOutTheProvidersLimit(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.agent.onStart = func(sp contract.WakeSpec) {
		f.read(t, sp, f.key())
		f.submit(sp, "pass")
	}
	f.exec(t, `UPDATE ao.providers SET hold_since=now(), hold_until=now()+interval '1 hour', hold_kind='session limit', hold_timed=true`)
	for range 2 {
		if n, err := f.checks.Tick(ctx); err != nil || n != 0 {
			t.Fatalf("held: %d started, %v", n, err)
		}
	}
	f.exec(t, `UPDATE ao.providers SET hold_since=NULL, hold_until=NULL`)
	n, err := f.checks.Tick(ctx)
	f.checks.Wait()
	if verdict, summary, _ := f.latest(f.key()); err != nil || n != 1 || verdict != "pass" {
		t.Fatalf("after the hold: %d started, %v, %q %q", n, err, verdict, summary)
	}
}

// While the factory is paused no check starts, neither the watcher's nor one the owner asked for: it stays queued and starts after the pause.
func TestAQueuedCheckWaitsWhilePaused(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	key := f.key()
	f.agent.onStart = func(sp contract.WakeSpec) {
		f.read(t, sp, key)
		f.submit(sp, "pass")
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO ao.settings(key, value) VALUES ('paused','true') ON CONFLICT (key) DO UPDATE SET value='true'`); err != nil {
		t.Fatal(err)
	}
	if queued, err := f.checks.Queue(ctx, key, f.owner()); err != nil || !queued {
		t.Fatal(queued, err)
	}
	n, err := f.checks.Tick(ctx)
	f.checks.Wait()
	if err != nil || n != 0 {
		t.Fatalf("paused: started %d, %v", n, err)
	}
	f.pool.Exec(ctx, `UPDATE ao.settings SET value='false' WHERE key='paused'`)
	n, err = f.checks.Tick(ctx)
	f.checks.Wait()
	if err != nil || n != 1 {
		t.Errorf("after the pause: started %d, %v", n, err)
	}
}
