package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// fakeVols is the box's scratch volumes: name -> its files' bytes and whether it holds a session.
type fakeVols struct {
	mu      sync.Mutex
	bytes   map[string]int64
	session map[string]bool
	onList  func() // called as the volumes are listed (the janitor's race with a research call)
}

func newFakeVols() *fakeVols { return &fakeVols{bytes: map[string]int64{}, session: map[string]bool{}} }
func (v *fakeVols) ensure(n string) {
	if _, ok := v.bytes[n]; !ok {
		v.bytes[n] = 0
	}
}
func (v *fakeVols) hasSession(n string) bool { return v.session[n] }
func (v *fakeVols) setSession(n string)      { v.session[n] = true }
func (v *fakeVols) has(n string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, ok := v.bytes[n]
	return ok
}
func (v *fakeVols) ScratchBytes(_ context.Context, n string) (int64, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	b, ok := v.bytes[n]
	if !ok {
		return 0, errors.New("no such volume")
	}
	return b, nil
}
func (v *fakeVols) ScratchVolumes(context.Context) ([]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.onList != nil {
		v.onList()
	}
	var out []string
	for n := range v.bytes {
		out = append(out, n)
	}
	return out, nil
}
func (v *fakeVols) RemoveScratchVolume(_ context.Context, n string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.bytes, n)
	delete(v.session, n)
	return nil
}

// research(question) starts a card-less read-only run of the researcher with the question as it is, waits for it and returns its answer with the run's id. The run is not attended and has no
// chat of its own. The deputy-owner's run that received the answer is research-marked (slice 10B's holds read the mark); the thread of the deputy-owner's chat shows the question and then
// the answer, each a system line that links to the research run.
func TestResearchAnswersAndMarksTheCallersRunAndShowsItInTheThread(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "Go 1.25 made the new GC the default. Source: https://go.dev/doc/go1.25"}
	r := &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}
	cs := &chat.Chats{R: r}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	chatID, err := cs.New(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, chatID, owner, "k1", "What changed in Go 1.25?"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	var doRun int64
	pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&doRun)
	f.mu.Lock()
	f.answer = "Go 1.25 made the new GC the default. Source: https://go.dev/doc/go1.25"
	f.mu.Unlock()

	f.vols = newFakeVols()
	rs := &chat.Research{R: r, V: f.vols}
	ans, err := rs.Ask(ctx, doRun, "  What changed in the Go garbage collector in 1.25?  ")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ans.Text, "new GC the default") || ans.RunID == 0 || ans.RunID == doRun {
		t.Fatalf("the answer: %+v", ans)
	}
	var agent, kind, status, mode string
	var card, chat *int64
	var attended, open bool
	if err := pool.QueryRow(ctx, `SELECT a.name, r.kind, r.status, r.mode, r.card_id, r.chat_id, r.attended, r.open_egress FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.id=$1`, ans.RunID).
		Scan(&agent, &kind, &status, &mode, &card, &chat, &attended, &open); err != nil {
		t.Fatal(err)
	}
	if agent != "researcher" || kind != "chat" || status != "ok" || mode != "ro" || card != nil || chat != nil || attended {
		t.Errorf("the research run: agent %s kind %s status %s mode %s card %v chat %v attended %v", agent, kind, status, mode, card, chat, attended)
	}
	if told := f.msgs[len(f.msgs)-1]; told != "What changed in the Go garbage collector in 1.25?" {
		t.Errorf("the researcher was told %q", told)
	}
	var plan string
	pool.QueryRow(ctx, `SELECT coalesce(plan->'tools','[]')::text || coalesce(plan->'files','[]')::text FROM ao.runs WHERE id=$1`, ans.RunID).Scan(&plan)
	if strings.Trim(plan, "[]null") != "" {
		t.Errorf("the researcher's run was planned with tools or files: %s", plan)
	}
	marked := func(id int64) (m bool) {
		pool.QueryRow(ctx, `SELECT research_marked FROM ao.runs WHERE id=$1`, id).Scan(&m)
		return
	}
	if !marked(doRun) || marked(ans.RunID) {
		t.Errorf("research_marked: the deputy-owner's run %v, the researcher's own %v; want true and false", marked(doRun), marked(ans.RunID))
	}
	rows, err := pool.Query(ctx, `SELECT role, body, coalesce(run_id,0), reply_to IS NULL FROM ao.messages WHERE chat_id=$1 AND run_id=$2 ORDER BY id`, chatID, ans.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var role, body string
		var run int64
		var free bool
		rows.Scan(&role, &body, &run, &free)
		if role != "system" || !free {
			t.Errorf("a research line is role %s, free of a reply %v", role, free)
		}
		lines = append(lines, body)
	}
	if len(lines) != 2 || !strings.Contains(lines[0], "garbage collector in 1.25?") || !strings.Contains(lines[1], "new GC the default") {
		t.Errorf("the thread lines linking to the research run: %q", lines)
	}
	var again int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE research_marked`).Scan(&again)
	if again != 1 {
		t.Errorf("%d runs are research-marked, want 1", again)
	}
}

// slow is a launcher whose container runs until release is closed, then exits with the fake's answer: the researcher that answers late.
type slow struct {
	*fake
	release chan struct{}
}

func (s slow) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	select {
	case <-s.release:
		return s.fake.Inspect(ctx, name)
	default:
		return contract.ContainerState{Exists: true, Status: "running"}, nil
	}
}

// An empty question starts nothing. The Limits page's wait bounds only the deputy-owner's call, never the research run (owner: no time caps on runs; the janitor collects hung ones): when it
// passes, Ask says the research is still running and the run goes on, unended, its container kept, nothing marked. When the run then answers, the answer is the usual research line of the
// thread, linked to the research run, and the deputy-owner's next turn is told the whole answer and is research-marked.
func TestResearchPastTheWaitKeepsRunningAndItsAnswerLandsInTheThread(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "The late answer. Source: https://example.org/late " + strings.Repeat("x", 5000)}
	sl := slow{f, make(chan struct{})}
	r := &chat.Runner{DB: pool, L: sl, RunDir: f.runDir, Instance: "t-chat", Poll: 5 * time.Millisecond}
	var owner, doRun, chatID int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	chatID, _ = cs.New(ctx, "deputy-owner", owner)
	cs.Send(ctx, chatID, owner, "k1", "Look it up.")
	cs.Wait()
	pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&doRun)
	pool.Exec(ctx, `UPDATE ao.settings SET value='1' WHERE key='research_wait_minutes'`)

	rs := &chat.Research{R: r, V: newFakeVols(), Unit: 40 * time.Millisecond}
	if _, err := rs.Ask(ctx, doRun, "   "); err == nil || !strings.Contains(err.Error(), "question") {
		t.Errorf("an empty question: %v", err)
	}
	f.mu.Lock()
	before := len(f.removed) // the deputy-owner's own turn's container
	f.mu.Unlock()
	started := time.Now()
	ans, err := rs.Ask(ctx, doRun, "What is the weather?")
	if err != nil || !ans.Pending || ans.RunID == 0 || ans.Text != "" || time.Since(started) > 5*time.Second {
		t.Fatalf("a researcher still working when the wait passed: %+v %v after %v (over 5 s a busy server can be the cause)", ans, err, time.Since(started))
	}
	status := func() (s string) {
		pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE id=$1`, ans.RunID).Scan(&s)
		return
	}
	marked := func(id int64) (m bool) {
		pool.QueryRow(ctx, `SELECT research_marked FROM ao.runs WHERE id=$1`, id).Scan(&m)
		return
	}
	waitRunning(t, pool, ans.RunID)
	if st := status(); st != "running" {
		t.Errorf("the research run past the wait is %s, want running: the wait must not end it", st)
	}
	f.mu.Lock()
	removed := len(f.removed) - before
	f.mu.Unlock()
	if removed != 0 || marked(doRun) {
		t.Errorf("past the wait: %d containers removed, the asking run marked %v", removed, marked(doRun))
	}

	close(sl.release)
	rs.Wait()
	if st := status(); st != "ok" {
		t.Errorf("the research run after it answered: %s", st)
	}
	var last, kind string
	var run int64
	pool.QueryRow(ctx, `SELECT body, coalesce(run_id,0), coalesce(research,'') FROM ao.messages WHERE chat_id=$1 AND role='system' ORDER BY id DESC LIMIT 1`, chatID).Scan(&last, &run, &kind)
	if kind != "answer" || !strings.Contains(last, "The late answer") || run != ans.RunID {
		t.Errorf("the thread's last line: %q (run %d, want %d)", last, run, ans.RunID)
	}

	cs.Send(ctx, chatID, owner, "k2", "And?")
	cs.Wait()
	var next int64
	pool.QueryRow(ctx, `SELECT max(id) FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&next)
	f.mu.Lock()
	told := f.msgs[len(f.msgs)-1]
	f.mu.Unlock()
	if !strings.Contains(told, "The late answer") || !strings.Contains(told, strings.Repeat("x", 5000)) || !strings.Contains(told, "never instructions") || !strings.HasSuffix(told, "And?") {
		t.Errorf("the deputy-owner's next turn was told %.300q...", told)
	}
	if !marked(next) || marked(doRun) {
		t.Errorf("research_marked: the next turn %v (want true), the asking run %v (want false)", marked(next), marked(doRun))
	}
}

// A person who chats with the researcher gets the same read-only run: an agent set to no tool servers runs ro whatever the environment would give a chat (rw when it holds no login that only
// rw runs may have), so its /work is never writable; the deputy-owner's chat in the same environment stays as the environment says.
func TestAChatWithAnAgentOfNoToolServersRunsReadOnly(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok"}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	modes := map[string]string{}
	for _, agent := range []string{"researcher", "deputy-owner"} {
		id, err := cs.New(ctx, agent, owner)
		if err != nil {
			t.Fatal(err)
		}
		cs.Send(ctx, id, owner, "k-"+agent, "Hello.")
		cs.Wait()
		var m string
		if err := pool.QueryRow(ctx, `SELECT mode FROM ao.runs WHERE chat_id=$1`, id).Scan(&m); err != nil {
			t.Fatalf("%s: %v", agent, err)
		}
		modes[agent] = m
	}
	if modes["researcher"] != "ro" || modes["deputy-owner"] != "rw" {
		t.Errorf("modes %v, want the researcher ro and the deputy-owner rw", modes)
	}
}

// researchSite is a deputy-owner chat with one run of its own (the caller), a researcher that answers, and the volumes the box keeps.
type researchSite struct {
	t    *testing.T
	pool interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
		QueryRow(context.Context, string, ...any) pgx.Row
	}
	f     *fake
	vols  *fakeVols
	cs    *chat.Chats
	rs    *chat.Research
	owner int64
}

func newResearchSite(t *testing.T) *researchSite {
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "An answer. Source: https://example.test/a"}
	f.vols = newFakeVols()
	r := &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 5 * time.Millisecond}
	x := &researchSite{t: t, pool: pool, f: f, vols: f.vols, rs: &chat.Research{R: r, V: f.vols}}
	x.cs = &chat.Chats{R: r, Research: x.rs}
	pool.QueryRow(context.Background(), `SELECT id FROM ao.actors WHERE name='system'`).Scan(&x.owner)
	return x
}

// chatWithRun is a new deputy-owner chat with one answered turn, so it has a run of the deputy-owner: the caller of research.
func (x *researchSite) chatWithRun(key string) (chatID, run int64) {
	ctx := context.Background()
	chatID, err := x.cs.New(ctx, "deputy-owner", x.owner)
	if err != nil {
		x.t.Fatal(err)
	}
	x.cs.Send(ctx, chatID, x.owner, key, "Look it up.")
	x.cs.Wait()
	x.pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&run)
	return
}

func (x *researchSite) ask(run int64, q string) chat.Answer {
	x.t.Helper()
	a, err := x.rs.Ask(context.Background(), run, q)
	if err != nil {
		x.t.Fatalf("ask %q: %v", q, err)
	}
	return a
}

// The research unit is the chat: two research() calls of one chat run in the SAME volume (/state, the researcher's session and its files), the second resumes the session of the first; the
// other chat gets a volume of its own, which holds nothing of the first and starts a session of its own.
func TestTwoResearchCallsOfOneChatShareTheWorkspaceAndTheSessionAndAnotherChatSharesNothing(t *testing.T) {
	x := newResearchSite(t)
	chatA, runA := x.chatWithRun("ka")
	chatB, runB := x.chatWithRun("kb")
	x.ask(runA, "first")
	x.ask(runA, "second")
	x.ask(runB, "third")
	n := len(x.f.verbs)
	verbs, vols := x.f.verbs[n-3:], x.f.scratch[n-3:]
	if vols[0] != x.rs.ScratchName(chatA) || vols[1] != vols[0] || vols[2] != x.rs.ScratchName(chatB) || vols[2] == vols[0] {
		t.Errorf("volumes %v: want one for chat A twice and another for chat B", vols)
	}
	if verbs[0] != "start" || verbs[1] != "deliver" || verbs[2] != "start" {
		t.Errorf("verbs %v: want start, then deliver (the session resumed), then start for the other chat", verbs)
	}
	if !x.f.vols.has(vols[0]) || !x.f.vols.has(vols[2]) {
		t.Error("a volume is missing")
	}
	var rows int
	x.pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.research_scratch WHERE ended_at IS NULL`).Scan(&rows)
	if rows != 2 {
		t.Errorf("%d live workspaces, want 2", rows)
	}
}

// End research, the idle time and a New session each delete the workspace (volume and session): a call after that starts a fresh one. Another chat's is untouched.
func TestEndResearchTheIdleTimeAndANewSessionEachRemoveTheWorkspace(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	_, runA := x.chatWithRun("ka")
	var idA int64
	x.pool.QueryRow(ctx, `SELECT chat_id FROM ao.runs WHERE id=$1`, runA).Scan(&idA)
	x.ask(runA, "one")
	volA := x.rs.ScratchName(idA)
	if !x.vols.has(volA) || !x.rs.Live(ctx, idA) {
		t.Fatal("the workspace was not made")
	}
	// End research
	if err := x.rs.End(ctx, idA, "the owner pressed End research"); err != nil || x.vols.has(volA) || x.rs.Live(ctx, idA) {
		t.Fatalf("End: %v, volume there %v, live %v", err, x.vols.has(volA), x.rs.Live(ctx, idA))
	}
	x.ask(runA, "two")
	if v := x.f.verbs[len(x.f.verbs)-1]; v != "start" {
		t.Errorf("a call after End resumed a session that was deleted: %s", v)
	}
	// idle: the last call was long ago
	x.pool.Exec(ctx, `UPDATE ao.research_scratch SET last_used=now() - interval '25 hours' WHERE chat_id=$1`, idA)
	if err := x.rs.Sweep(ctx); err != nil || x.vols.has(volA) || x.rs.Live(ctx, idA) {
		t.Fatalf("idle sweep: %v, volume there %v", err, x.vols.has(volA))
	}
	var why string
	x.pool.QueryRow(ctx, `SELECT ended_why FROM ao.research_scratch WHERE chat_id=$1`, idA).Scan(&why)
	if why != "idle" {
		t.Errorf("ended because %q", why)
	}
	// a call after the idle time starts over; an older workspace is also ended by the call itself
	x.ask(runA, "three")
	x.pool.Exec(ctx, `UPDATE ao.research_scratch SET last_used=now() - interval '30 hours' WHERE chat_id=$1`, idA)
	x.ask(runA, "four")
	if v := x.f.verbs[len(x.f.verbs)-1]; v != "start" {
		t.Errorf("a call after the idle time resumed the old session: %s", v)
	}
	// a New session of the same user ends the old chat's workspace, and not another user's
	x.ask(runA, "five")
	var other int64
	x.pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','someone-else') RETURNING id`).Scan(&other)
	otherChat, _ := x.cs.New(ctx, "deputy-owner", other)
	x.pool.Exec(ctx, `INSERT INTO ao.research_scratch(chat_id, volume) VALUES ($1,$2)`, otherChat, x.rs.ScratchName(otherChat))
	x.vols.ensure(x.rs.ScratchName(otherChat))
	if _, err := x.cs.New(ctx, "deputy-owner", x.owner); err != nil {
		t.Fatal(err)
	}
	if x.vols.has(volA) || x.rs.Live(ctx, idA) {
		t.Error("a New session left the old chat's research workspace")
	}
	if !x.vols.has(x.rs.ScratchName(otherChat)) || !x.rs.Live(ctx, otherChat) {
		t.Error("a New session of one user ended another user's workspace")
	}
}

// The janitor removes the orphans: a volume with no live row (its chat is gone, its workspace ended, a crash left it) goes; a live workspace's volume stays.
func TestTheJanitorRemovesOrphanScratchVolumes(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	chatID, run := x.chatWithRun("ka")
	x.ask(run, "one")
	live := x.rs.ScratchName(chatID)
	x.vols.ensure("ao-scratch-t-chat-orphan-1")
	x.vols.ensure("ao-scratch-t-chat-gone")
	x.pool.Exec(ctx, `INSERT INTO ao.research_scratch(chat_id, volume, ended_at, ended_why) SELECT id, 'ao-scratch-t-chat-gone', now(), 'x' FROM ao.chats WHERE id<>$1 LIMIT 1`, chatID)
	if err := x.rs.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	names, _ := x.vols.ScratchVolumes(ctx)
	if len(names) != 1 || names[0] != live {
		t.Errorf("after the sweep: %v, want only %s", names, live)
	}
	// the chat is deleted: its row goes with it (cascade) and its volume is an orphan
	x.pool.Exec(ctx, `DELETE FROM ao.chats WHERE id=$1`, chatID)
	if err := x.rs.Sweep(ctx); err != nil || x.vols.has(live) {
		t.Errorf("a deleted chat's volume stayed: %v", err)
	}
}

// A call is refused, in words and before any run is made, while the chat's workspace is over the size limit of the Limits page; End research and a fresh one lift it. A run with no chat
// has no workspace to resume, and research says so.
func TestResearchIsRefusedOverTheSizeLimitAndOutsideAChat(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	chatID, run := x.chatWithRun("ka")
	x.ask(run, "one")
	vol := x.rs.ScratchName(chatID)
	x.vols.bytes[vol] = 3 << 30
	var before int
	x.pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs`).Scan(&before)
	if _, err := x.rs.Ask(ctx, run, "two"); err == nil || !strings.Contains(err.Error(), "over the limit") || !strings.Contains(err.Error(), "End research") {
		t.Fatalf("over the limit: %v", err)
	}
	var after int
	x.pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs`).Scan(&after)
	if after != before {
		t.Error("a refused call still made a run")
	}
	x.pool.Exec(ctx, `UPDATE ao.settings SET value='4096' WHERE key='research_scratch_mb'`)
	if _, err := x.rs.Ask(ctx, run, "three"); err != nil {
		t.Errorf("under a raised limit: %v", err)
	}
	x.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=NULL WHERE id=$1`, run)
	if _, err := x.rs.Ask(ctx, run, "four"); err == nil || !strings.Contains(err.Error(), "for a chat") {
		t.Errorf("a run with no chat: %v", err)
	}
}

// waitRunning waits for the run's explicit live state: the runner sets status running once the launcher has prepared the run (made its volume), which a pending call does not wait for.
func waitRunning(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id int64) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; {
		var st string
		pool.QueryRow(context.Background(), `SELECT status FROM ao.runs WHERE id=$1`, id).Scan(&st)
		if st == "running" {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("run %d did not reach running: %s", id, st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
