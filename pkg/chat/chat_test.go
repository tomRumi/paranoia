package chat_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// fake is the launcher of a turn: it renders the run's files as the walls do, and on Start the "agent" writes its answer to the outbox and exits.
type fake struct {
	mu      sync.Mutex
	runDir  string
	rd      *render.Renderer
	msgs    []string          // the wake text of each prepared run (inbox/msg.json "text")
	files   map[string][]byte // the files of the last prepared run
	started []string
	removed []string
	inv     []contract.ContainerInfo
	answer  string
	exit    int       // the exit code the container ends with
	report  string    // the harness's result.json the exited container reports ("" = none)
	got     string    // the harness's /outbox/received.json the exited container reports ("" = none)
	vols    *fakeVols // the scratch volumes a run with ScratchVolume has (nil: none are kept)
	verbs   []string  // the verb each started run was given, after the launcher's downgrade
	scratch []string  // the scratch volume of each started run
}

func (f *fake) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	if err := dbtest.WritePlan(ctx, f.rd.Pool, sp.RunKey); err != nil { // the grant records the plan before the render (pkg/broker RecordGrant)
		return sp, err
	}
	files, err := f.rd.Render(ctx, sp)
	if err != nil {
		return sp, err
	}
	var m struct{ Text string }
	json.Unmarshal(files["inbox/msg.json"], &m)
	f.mu.Lock()
	f.msgs = append(f.msgs, m.Text)
	f.files = files
	if sp.ScratchVolume != "" && f.vols != nil { // the launcher's Prepare: the volume is made, and a continuation needs the session the volume holds
		f.vols.ensure(sp.ScratchVolume)
		if sp.Verb == "deliver" && !f.vols.hasSession(sp.ScratchVolume) {
			sp.Verb = "start"
		}
	}
	f.mu.Unlock()
	return sp, os.MkdirAll(filepath.Join(f.runDir, sp.Name, "outbox"), 0o755)
}

func (f *fake) Start(_ context.Context, sp contract.WakeSpec) error {
	f.mu.Lock()
	f.started = append(f.started, sp.Name)
	f.verbs, f.scratch = append(f.verbs, sp.Verb), append(f.scratch, sp.ScratchVolume)
	if sp.ScratchVolume != "" && f.vols != nil {
		f.vols.setSession(sp.ScratchVolume)
	}
	f.mu.Unlock()
	return os.WriteFile(filepath.Join(f.runDir, sp.Name, "outbox", "turn-1.txt"), []byte(f.answer), 0o644)
}

func (f *fake) Inspect(_ context.Context, name string) (contract.ContainerState, error) {
	st := contract.ContainerState{Exists: true, Status: "exited", ExitCode: f.exit}
	if f.got != "" {
		st.Received = json.RawMessage(f.got)
	}
	if f.report != "" {
		st.Report = json.RawMessage(f.report)
	}
	return st, nil
}

func (f *fake) Stop(context.Context, string, time.Duration) error { return nil }

func (f *fake) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	f.removed = append(f.removed, name)
	f.mu.Unlock()
	return nil
}

func (f *fake) Inventory(context.Context) ([]contract.ContainerInfo, error) { return f.inv, nil }

// Site is a seeded database with the owner's config (seedtest: the deputy-owner on an OAuth model), the claude harness installed and every env image pinned, so the deputy-owner's runs
// have their full provenance.
func site(t *testing.T) *pgxpool.Pool {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool)
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(d, "manifest.json"), []byte(`{"name":"claude","version":"1","auth":["anthropic_oauth","anthropic_key"]}`), 0o644)
	if _, _, _, err := seed.InstallHarness(ctx, pool, d, true, true); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.env_versions SET image_digest='sha256:test' WHERE image_digest IS NULL`)
	return pool
}

// A chat turn is a run with no card (kind chat, slot_pool chat) on the deputy-owner's current version (the owner's model, seedtest), told the owner's words as they are; a double send is
// one message and one run; the answer is stored with a link to its run; the row is ended and the container removed.
func TestAChatTurnIsOneRunAndADoubleSendIsActedOnOnce(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "The CI is green on the last revision.\n\nNothing to propose."}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := cs.Open(ctx, "deputy-owner", owner); again != id {
		t.Fatalf("a second Open made another chat: %d %d", id, again)
	}
	m1, dup1, err := cs.Send(ctx, id, owner, "k1", "How is the CI?")
	if err != nil || dup1 {
		t.Fatal(err, dup1)
	}
	m2, dup2, err := cs.Send(ctx, id, owner, "k1", "How is the CI?")
	if err != nil || !dup2 || m2 != m1 {
		t.Fatalf("the double send was not the same message: %d %d %v %v", m1, m2, dup2, err)
	}
	cs.Wait()
	var runs int
	var kind, status, slot, model string
	var card *int64
	pool.QueryRow(ctx, `SELECT count(*) OVER (), kind, status, slot_pool, model, card_id FROM ao.runs WHERE chat_id=$1`, id).Scan(&runs, &kind, &status, &slot, &model, &card)
	if runs != 1 || kind != "chat" || status != "ok" || slot != "chat" || card != nil || model != "claude-opus-5-5" {
		t.Fatalf("runs %d kind %s status %s slot %s card %v model %s; want one ok chat run on claude-opus-5-5 with no card", runs, kind, status, slot, card, model)
	}
	if len(f.msgs) != 1 || f.msgs[0] != "How is the CI?" {
		t.Errorf("the agent was told %q, want the owner's words as they are", f.msgs)
	}
	ms, err := cs.Messages(ctx, id)
	if err != nil || len(ms) != 2 || ms[1].Role != "agent" || ms[1].RunID == 0 || ms[1].Body != "The CI is green on the last revision.\n\nNothing to propose." || ms[0].Pending {
		t.Fatalf("thread %+v %v", ms, err)
	}
	if len(f.removed) != 1 || f.removed[0] != f.started[0] {
		t.Errorf("started %v removed %v: the turn's container is removed when it ends", f.started, f.removed)
	}
}

// stopAtPrepare is a launcher whose Prepare is still going when the app stops: it returns the app's context error.
type stopAtPrepare struct {
	*fake
	in chan struct{}
}

func (s stopAtPrepare) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	close(s.in)
	<-ctx.Done()
	return sp, ctx.Err()
}

// The app stopping is never the run's failure, at whatever step it lands: a stop during prepare leaves the run live for the next start's sweep (lost, in words), as a stop while the
// run is followed does. Ended here as failed, the stop was written as the run's own fault ("the run could not start: context canceled") and a deputy check that had begun lost its
// verdict to it (chain-fn-final, TestARestartMidCheckIsCannotCheckAndCheckNowRetries).
func TestAStopBeforeTheRunIsFollowedIsNotItsFailure(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	l := stopAtPrepare{fake: &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}}, in: make(chan struct{})}
	r := &chat.Runner{DB: pool, L: l, RunDir: l.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}
	t1 := chat.Turn{Kind: "chat", RunKey: "chat:9:m2", Agent: "deputy-owner", Mode: "rw"}
	id, _, err := r.Insert(ctx, t1)
	if err != nil {
		t.Fatal(err)
	}
	life, stop := context.WithCancel(ctx)
	go func() { <-l.in; stop() }()
	if o := r.Run(life, id, t1); o.Status != "running" {
		t.Fatalf("a stop during prepare: %+v, want running (the next start ends it)", o)
	}
	var st string
	pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE id=$1`, id).Scan(&st)
	if st != "starting" {
		t.Fatalf("the run is %s after the app stopped during its prepare, want starting (live until the sweep)", st)
	}
	if _, err := r.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE id=$1`, id).Scan(&st)
	if st != "lost" {
		t.Errorf("after the next start's sweep the run is %s, want lost", st)
	}
}

// At start the chat instance clears what a restart left: its containers are removed and its live runs are lost, in words; a card run is not touched.
func TestTheSweepClearsItsOwnInstance(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, inv: []contract.ContainerInfo{{Name: "chat-9-m1"}}}
	r := &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat"}
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:9:m1", Agent: "deputy-owner", Mode: "rw"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dbtest.InsertRun(ctx, pool, "card-run-1", "rw", "placeholder", 77); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	var chatSt, cardSt, reason string
	pool.QueryRow(ctx, `SELECT status, coalesce(reason,'') FROM ao.runs WHERE run_key='chat:9:m1'`).Scan(&chatSt, &reason)
	pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE run_key='card-run-1'`).Scan(&cardSt)
	if chatSt != "lost" || reason == "" || cardSt != "starting" || len(f.removed) != 1 {
		t.Errorf("chat run %s (%q), card run %s, removed %v", chatSt, reason, cardSt, f.removed)
	}
}

// B1 fix 10: a message queued behind a long turn stays pending however long it waits (no time window), and one that a restart cut off is ended at the next start with a system line
// in words, never left to vanish.
func TestAQueuedMessageStaysPendingAndARestartEndsItInWords(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: &fake{runDir: t.TempDir()}, RunDir: t.TempDir(), Instance: "t-chat"}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	// two user messages written ten minutes ago, no run yet (queued behind a turn that is still running), and an answer to the FIRST only
	var m1, m2 int64
	pool.QueryRow(ctx, `INSERT INTO ao.messages(chat_id, role, body, client_key, created_by, created_at) VALUES ($1,'user','one','a',$2,now()-interval '10 minutes') RETURNING id`, id, owner).Scan(&m1)
	pool.QueryRow(ctx, `INSERT INTO ao.messages(chat_id, role, body, client_key, created_by, created_at) VALUES ($1,'user','two','b',$2,now()-interval '10 minutes') RETURNING id`, id, owner).Scan(&m2)
	pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, reply_to, created_by) SELECT $1,'agent','answer one',$2,agent_id FROM ao.chats WHERE id=$1`, id, m1)
	ms, _ := cs.Messages(ctx, id)
	if len(ms) != 3 || ms[0].Pending || !ms[1].Pending {
		t.Fatalf("one answered, two queued: %+v; want two still pending", ms)
	}
	if n, err := cs.Recover(ctx); n != 1 || err != nil {
		t.Fatalf("recover: %d %v", n, err)
	}
	ms, _ = cs.Messages(ctx, id)
	if len(ms) != 4 || ms[1].Pending || ms[3].Role != "system" || !strings.Contains(ms[3].Body, "restarted") {
		t.Fatalf("after a restart: %+v", ms)
	}
}

// A chat run is read-only when the system project's env version carries a tool credential that is not marked in_ro (such a secret is for rw runs only); with none, or with only in_ro ones, it keeps rw
// (the deputy's write-class tools need an rw run). The mode and the reason are in the run's history row, in words.
func TestAChatRunIsReadOnlyWhenItsEnvHoldsAnRwOnlySecret(t *testing.T) {
	for _, c := range []struct{ name, secrets, mode, why string }{
		{"none", `[]`, "rw", "holds no login"},
		{"only in_ro", `[{"secret_ref_id":1,"file_name":"a","in_ro":true}]`, "rw", "holds no login"},
		{"rw-only", `[{"secret_ref_id":1,"file_name":"a","in_ro":true},{"secret_ref_id":2,"file_name":"b","in_ro":false}]`, "ro", "holds a login"},
		{"in_ro missing", `[{"secret_ref_id":2,"file_name":"b"}]`, "ro", "holds a login"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			pool := site(t)
			if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET secrets=$1::jsonb WHERE id=(SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system')`, c.secrets); err != nil {
				t.Fatal(err)
			}
			f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok"}
			cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
			var owner int64
			pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
			id, _ := cs.Open(ctx, "deputy-owner", owner)
			if _, _, err := cs.Send(ctx, id, owner, "k", "hi"); err != nil {
				t.Fatal(err)
			}
			cs.Wait()
			var mode, summary string
			pool.QueryRow(ctx, `SELECT r.mode, coalesce(h.summary,'') FROM ao.runs r LEFT JOIN ao.history h ON h.run_id=r.id AND h.action='chat.mode' WHERE r.chat_id=$1`, id).Scan(&mode, &summary)
			if mode != c.mode || !strings.Contains(summary, c.why) {
				t.Fatalf("mode %q history %q; want mode %s and a line saying %q", mode, summary, c.mode, c.why)
			}
		})
	}
}

// Design fn-projenv 7: every run with no card of its own runs in the system project's environment, whatever the agent's default_env_id says (the column is not read); a check runs in
// its card's project's environment. Red before commit 6: the runner took default_env_id, so the chat ran on whatever env the agent's version named.
func TestACardlessRunRecordsTheSystemProjectsEnv(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	r := &chat.Runner{DB: pool, L: &fake{runDir: t.TempDir()}, RunDir: t.TempDir(), Instance: "t-chat"}
	// the agent's version names another env (the template): it must not be the one the chat runs in
	if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET default_env_id=(SELECT id FROM ao.envs WHERE kind='template')`); err != nil {
		t.Fatal(err)
	}
	var sysEnv, demo, demoEnv int64
	pool.QueryRow(ctx, `SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system'`).Scan(&sysEnv)
	pool.QueryRow(ctx, `SELECT p.id, e.current_version_id FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id WHERE p.slug='demo'`).Scan(&demo, &demoEnv)
	if sysEnv == 0 || demoEnv == 0 || sysEnv == demoEnv {
		t.Fatalf("fixture: system env version %d, demo env version %d", sysEnv, demoEnv)
	}
	// the goals are pinned like the environment: the system project's for a chat, the card's project's for a check (red before: a chat had none, so none ever ran)
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET goals='the factory files every finding as a card' WHERE kind='system'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET goals='demo goals' WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m1", Agent: "deputy-owner", Mode: "rw"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "check", RunKey: "deputy-check:x:p1:a1", Agent: "deputy-owner", Project: demo, Mode: "ro"}); err != nil {
		t.Fatal(err)
	}
	var chatEnv, checkEnv int64
	var checkProject *int64
	pool.QueryRow(ctx, `SELECT env_version_id FROM ao.runs WHERE run_key='chat:1:m1'`).Scan(&chatEnv)
	pool.QueryRow(ctx, `SELECT env_version_id, project_id FROM ao.runs WHERE run_key='deputy-check:x:p1:a1'`).Scan(&checkEnv, &checkProject)
	var chatGoals, checkGoals string
	pool.QueryRow(ctx, `SELECT coalesce(g.body_md,'') FROM ao.runs r LEFT JOIN ao.goals_versions g ON g.id=r.goals_version_id WHERE r.run_key='chat:1:m1'`).Scan(&chatGoals)
	pool.QueryRow(ctx, `SELECT coalesce(g.body_md,'') FROM ao.runs r LEFT JOIN ao.goals_versions g ON g.id=r.goals_version_id WHERE r.run_key='deputy-check:x:p1:a1'`).Scan(&checkGoals)
	if chatGoals != "the factory files every finding as a card" || checkGoals != "demo goals" {
		t.Errorf("pinned goals: chat %q, check %q; want the system project's and demo's", chatGoals, checkGoals)
	}
	// goals cleared on the page pin nothing: readiness then refuses the turn in words, as it refuses a card run (ci/features/runs/agent-given.sh 6b)
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET goals='' WHERE kind='system'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m3", Agent: "deputy-owner", Mode: "rw"}); err != nil {
		t.Fatal(err)
	}
	var cleared *int64
	pool.QueryRow(ctx, `SELECT goals_version_id FROM ao.runs WHERE run_key='chat:1:m3'`).Scan(&cleared)
	if cleared != nil {
		t.Errorf("a chat after the system project's goals were cleared pinned goals version %d; want none", *cleared)
	}
	if chatEnv != sysEnv {
		t.Errorf("the chat ran on env version %d, want the system project's %d", chatEnv, sysEnv)
	}
	if checkEnv != demoEnv || checkProject == nil || *checkProject != demo {
		t.Errorf("the check ran on env version %d (project %v), want demo's %d with the run of project %d", checkEnv, checkProject, demoEnv, demo)
	}
	// no env on the system project: a chat refuses in words, it does not fall back to the agent's default
	dbtest.UnownEnvs(t, ctx, pool, "p.kind='system'") // a state the data refuses (0705); the chat's refusal stays the defence
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m2", Agent: "deputy-owner", Mode: "rw"}); err == nil || !strings.Contains(err.Error(), "system project") {
		t.Errorf("a chat with no system env: %v; want a refusal naming the system project", err)
	}
}

// A check of a card in project P is a call of P (R6-15): the deputy's run is given P's secret its environment lists, and is refused another project's. Red before: the check's run had no
// project, so the broker's one project-scope rule refused P's own secret ("this call is of project \"\"").
func TestACheckIsGivenItsCardsProjectsSecretAndNotAnotherProjects(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	r := &chat.Runner{DB: pool, L: &fake{runDir: t.TempDir()}, RunDir: t.TempDir(), Instance: "t-chat"}
	var demo int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&demo)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('demo-login','projects/demo/login','password'), ('other-login','projects/other/login','password')`); err != nil {
		t.Fatal(err)
	}
	listed := func(name string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET secrets=jsonb_build_array(jsonb_build_object('secret_ref_id',(SELECT id FROM ao.secret_refs WHERE name=$1),'file_name','login','in_ro',true))
			WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$2)`, name, demo); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "check", RunKey: "deputy-check:x:p1:a1", Agent: "deputy-owner", Project: demo, Mode: "ro"}); err != nil {
		t.Fatal(err)
	}
	listed("demo-login")
	g, err := broker.BuildGrant(ctx, pool, "deputy-check:x:p1:a1")
	if err != nil || len(g.Files) != 1 || g.Files[0].Ref.Name != "demo-login" {
		t.Fatalf("the check of a card of demo is refused demo's own secret: %v %+v", err, g.Files)
	}
	listed("other-login")
	if _, err := broker.BuildGrant(ctx, pool, "deputy-check:x:p1:a1"); err == nil || !strings.Contains(err.Error(), `belongs to project "other"`) {
		t.Fatalf("the check of a card of demo is given another project's secret: %v", err)
	}
}

// A chat run records what its harness says it received beside the launcher's half, as a card run does (one store function): the run page compares both with the plan.
func TestAChatRunRecordsWhatTheHarnessReceived(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok", got: `{"source":"fake","skills":["a\u0000"],"junk":{"x":1}}`}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "hi"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE chat_id=$1 AND received->'harness'->'skills'->>0='a'`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("chat runs with the harness half recorded: %d, want 1", n)
	}
}

// Bundle U item 3: a chat or check run records what it did (turns, tokens, why it stopped) from the harness's report, like a card run (store.ReportStatsSet); a value of the wrong type is not stored.
func TestAChatRunRecordsItsTurnsAndTokens(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok", report: `{"turns":4,"input_tokens":201810,"output_tokens":967,"cache_tokens":"many","model_calls":6,"stop_reason":"end_turn"}`}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "hi"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	var got string
	pool.QueryRow(ctx, `SELECT turns||':'||input_tokens||':'||output_tokens||':'||cache_tokens||':'||coalesce(stop_reason,'')||':'||model_calls FROM ao.runs WHERE chat_id=$1`, id).Scan(&got)
	if got != "4:201810:967:0:end_turn:6" {
		t.Fatalf("what the chat run recorded: %q", got)
	}
}

// Every live agent can be chatted with (not archived, with a current version), and a user has many sessions with one: Open is the newest, New starts another, Sessions lists them
// newest first with a label (the title, else the first thing the user wrote, else "New session"). A chat is only ever reached as its user's chat with its own agent.
func TestAgentsAreReadFromTheDatabaseAndAUserHasManySessions(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: &fake{runDir: t.TempDir()}, RunDir: t.TempDir(), Instance: "t-chat"}}
	var owner, other int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='architect'`).Scan(&other)
	got, err := cs.Agents(ctx)
	if err != nil || strings.Join(got, ",") != "architect,deputy-owner,engineer,researcher,reviewer,tester" {
		t.Fatalf("agents %v %v; want every seeded agent", got, err)
	}
	pool.Exec(ctx, `UPDATE ao.agents SET archived_at=now() WHERE name='tester'`)
	pool.Exec(ctx, `UPDATE ao.agents SET current_version_id=NULL WHERE name='reviewer'`)
	if got, _ = cs.Agents(ctx); strings.Join(got, ",") != "architect,deputy-owner,engineer,researcher" {
		t.Errorf("agents %v: an archived agent or one with no current version is listed", got)
	}
	if _, err := cs.New(ctx, "tester", owner); err == nil {
		t.Error("a session was started with an archived agent")
	}
	if _, err := cs.New(ctx, "reviewer", owner); err == nil {
		t.Error("a session was started with an agent that has no version")
	}

	first, err := cs.Open(ctx, "engineer", owner)
	if err != nil {
		t.Fatal(err)
	}
	second, err := cs.New(ctx, "engineer", owner)
	if err != nil || second == first {
		t.Fatalf("new session %d %v (first %d)", second, err, first)
	}
	if again, _ := cs.Open(ctx, "engineer", owner); again != second {
		t.Errorf("Open gave chat %d, want the newest, %d", again, second)
	}
	pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, client_key, created_by) VALUES ($1,'user','Plan the migration of the billing tables to the new schema, then list the risks','a',$2)`, first, owner)
	pool.Exec(ctx, `UPDATE ao.chats SET title='Named one' WHERE id=$1`, first)
	ss, err := cs.Sessions(ctx, "engineer", owner, "owner")
	if err != nil || len(ss) != 2 || ss[0].ID != second || ss[1].ID != first {
		t.Fatalf("sessions %+v %v; want newest first", ss, err)
	}
	if ss[0].Label != "New session" || ss[1].Label != "Named one" || ss[0].At.IsZero() {
		t.Errorf("labels %q %q at %v", ss[0].Label, ss[1].Label, ss[0].At)
	}
	pool.Exec(ctx, `UPDATE ao.chats SET title='' WHERE id=$1`, first)
	if ss, _ = cs.Sessions(ctx, "engineer", owner, "owner"); ss[1].Label != "Plan the migration of the billing tables…" {
		t.Errorf("a long first message is trimmed: %q", ss[1].Label)
	}
	pool.Exec(ctx, `UPDATE ao.messages SET body='## Plan the **billing** [move](/card/PAR-1)' WHERE chat_id=$1`, first)
	if ss, _ = cs.Sessions(ctx, "engineer", owner, "owner"); ss[1].Label != "Plan the billing move" {
		t.Errorf("a label shows the marks: %q", ss[1].Label)
	}
	if ss, _ = cs.Sessions(ctx, "engineer", other, "owner"); len(ss) != 0 {
		t.Errorf("another user sees %+v", ss)
	}
	if ss, _ = cs.Sessions(ctx, "deputy-owner", owner, "owner"); len(ss) != 0 {
		t.Errorf("another agent's sessions: %+v", ss)
	}

	if err := cs.Owns(ctx, first, "engineer", owner, "owner"); err != nil {
		t.Errorf("own chat: %v", err)
	}
	for name, c := range map[string]struct {
		id    int64
		agent string
		by    int64
	}{"another agent": {first, "deputy-owner", owner}, "another user": {first, "engineer", other}, "no such chat": {999999, "engineer", owner}} {
		if err := cs.Owns(ctx, c.id, c.agent, c.by, "owner"); !errors.Is(err, chat.ErrNotYours) {
			t.Errorf("%s: %v, want ErrNotYours", name, err)
		}
	}
}

// A message sent beside a page: the turn reads what the app says of the page in front of the owner's words, the stored body stays the owner's, and a message without a page is told as it is.
func TestAMessageSentBesideAPageTellsTheTurnWhichPage(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok"}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	page := &chat.PageRef{Path: "/decisions", Title: "Decisions", Told: "[page /decisions]\n\n"}
	if _, _, err := cs.SendFrom(ctx, id, owner, "p1", "What is this?", page); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	if _, _, err := cs.Send(ctx, id, owner, "p2", "And now?"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	if len(f.msgs) != 2 || f.msgs[0] != "[page /decisions]\n\nWhat is this?" || f.msgs[1] != "And now?" {
		t.Fatalf("the agent was told %q", f.msgs)
	}
	ms, err := cs.Messages(ctx, id)
	if err != nil || len(ms) != 4 {
		t.Fatalf("thread %+v %v", ms, err)
	}
	if ms[0].Body != "What is this?" || ms[0].Page == nil || ms[0].Page.Path != "/decisions" || ms[0].Page.Told != "" || ms[2].Page != nil {
		t.Errorf("stored %+v and %+v", ms[0], ms[2])
	}
}

// PAR-187: a turn that ends on the model's limit says so in words and holds the provider, as a card's run does.
func TestATurnThatMeetsTheLimitHoldsTheProvider(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, exit: 12, report: `{"limit":{"kind":"weekly limit","resets_at":0,"text":"You've hit your weekly limit"}}`}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "hi"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	var reason string
	var held int
	pool.QueryRow(ctx, `SELECT reason FROM ao.runs WHERE chat_id=$1`, id).Scan(&reason)
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.providers WHERE hold_since IS NOT NULL AND hold_kind='weekly limit'`).Scan(&held)
	if !strings.Contains(reason, "the weekly limit is reached, tries again at") || held != 1 {
		t.Fatalf("reason %q, %d holds", reason, held)
	}
}
