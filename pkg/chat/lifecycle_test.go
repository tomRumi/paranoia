package chat_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// held is the launcher of turns that stay under way: while prepare is set a run is starting, while hold is set its container is running until it is stopped.
type held struct {
	*fake
	mu      sync.Mutex
	hold    bool
	prepare bool
	release chan struct{}
	stopped map[string]bool
}

func (h *held) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	h.mu.Lock()
	wait := h.prepare
	h.mu.Unlock()
	if wait {
		select {
		case <-ctx.Done():
			return sp, ctx.Err()
		case <-h.release:
		}
	}
	return h.fake.Prepare(ctx, sp)
}

func (h *held) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	h.mu.Lock()
	running := h.hold && !h.stopped[name]
	h.mu.Unlock()
	if running {
		return contract.ContainerState{Exists: true, Status: "running"}, nil
	}
	return h.fake.Inspect(ctx, name)
}

func (h *held) Stop(_ context.Context, name string, _ time.Duration) error {
	h.mu.Lock()
	h.stopped[name] = true
	h.mu.Unlock()
	return nil
}

type life struct {
	t             *testing.T
	ctx           context.Context
	cs            *chat.Chats
	l             *held
	owner, system int64
	files         string
}

func newLife(t *testing.T) *life {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "Done."}
	l := &held{fake: f, release: make(chan struct{}), stopped: map[string]bool{}}
	files := t.TempDir()
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: l, RunDir: f.runDir, Instance: "t-chat", Poll: 5 * time.Millisecond}, Files: &store.Cards{DB: pool, Files: files, MaxFile: 1 << 20}}
	x := &life{t: t, ctx: ctx, cs: cs, l: l, files: files}
	x.owner = dbtest.User(t, ctx, pool, "the-owner", "owner", "x")
	x.scan(&x.system, `SELECT id FROM ao.actors WHERE name='system'`)
	return x
}

func (x *life) exec(q string, args ...any) {
	x.t.Helper()
	if _, err := x.cs.R.DB.Exec(x.ctx, q, args...); err != nil {
		x.t.Fatal(err)
	}
}

func (x *life) scan(to any, q string, args ...any) {
	x.t.Helper()
	if err := x.cs.R.DB.QueryRow(x.ctx, q, args...).Scan(to); err != nil {
		x.t.Fatal(q, err)
	}
}

func (x *life) count(q string, args ...any) (n int) {
	x.t.Helper()
	x.scan(&n, q, args...)
	return n
}

// start begins a session with its first message and waits for the answer.
func (x *life) start(key, text string, ups ...chat.Upload) int64 {
	x.t.Helper()
	id, _, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, key, text, ups...)
	if err != nil {
		x.t.Fatal(err)
	}
	x.cs.Wait()
	return id
}

func (x *life) await(what, q string, args ...any) {
	x.t.Helper()
	for end := time.Now().Add(20 * time.Second); x.count(q, args...) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			x.t.Fatal("waited in vain for " + what)
		}
	}
}

func TestASessionBeginsWithItsFirstMessageOnce(t *testing.T) {
	x := newLife(t)
	if id, err := x.cs.Newest(x.ctx, "deputy-owner", x.owner); err != nil || id != 0 {
		t.Fatal(id, err)
	}
	if _, _, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, "k0", "   "); err == nil {
		t.Error("an empty message started a session")
	}
	if _, _, err := x.cs.Start(x.ctx, "nobody", x.owner, "k0", "Hello"); err == nil {
		t.Error("a session with an agent that is not there")
	}
	if n := x.count(`SELECT count(*) FROM ao.chats`); n != 0 {
		t.Fatalf("a refused first message left %d sessions", n)
	}
	a, dup, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, "k1", "Hello")
	if err != nil || dup {
		t.Fatal(dup, err)
	}
	b, dup, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, "k1", "Hello")
	x.cs.Wait()
	if err != nil || !dup || b != a {
		t.Fatalf("the same form sent twice made another session: %d %d %v %v", a, b, dup, err)
	}
	if n := x.count(`SELECT count(*) FROM ao.messages WHERE chat_id=$1 AND role='user'`, a); n != 1 {
		t.Errorf("%d messages", n)
	}
	if id, _ := x.cs.Newest(x.ctx, "deputy-owner", x.owner); id != a {
		t.Errorf("newest %d, want %d", id, a)
	}
	// every turn of a session is told to call it one, the first and a resumed one
	told := func() bool {
		return strings.Contains(string(x.l.fake.files["config/role.md"]), "Call this conversation a session, as the page does")
	}
	if !told() {
		t.Error("the first turn is not told")
	}
	x.l.fake.files = nil
	if _, _, err := x.cs.Send(x.ctx, a, x.owner, "k2", "And again"); err != nil {
		t.Fatal(err)
	}
	x.cs.Wait()
	if !told() {
		t.Error("the next turn is not told")
	}
}

func TestOnlyItsUserChangesASessionAndAScheduleKeepsItsOwn(t *testing.T) {
	x := newLife(t)
	id := x.start("k1", "Plan the release")
	other := dbtest.User(t, x.ctx, x.cs.R.DB, "second-owner", "owner", "x")
	var sched, scheduled int64
	x.scan(&sched, `INSERT INTO ao.schedules(name, prompt, spec, next_run_at, created_by) VALUES ('Daily','Check.','daily at 06:00', now(), $1) RETURNING id`, x.owner)
	x.scan(&scheduled, `INSERT INTO ao.chats(agent_id, title, created_by, schedule_id, created_at) SELECT id, 'Daily', $1, $2, now()-interval '90 days' FROM ao.agents WHERE name='deputy-owner' RETURNING id`, x.owner, sched)
	for name, do := range map[string]func(int64, int64) error{
		"rename": func(c, by int64) error { return x.cs.Rename(x.ctx, c, by, "mine now") },
		"stop":   func(c, by int64) error { return x.cs.Stop(x.ctx, c, by) },
		"end":    func(c, by int64) error { return x.cs.End(x.ctx, c, by) },
		"delete": func(c, by int64) error { return x.cs.Delete(x.ctx, c, by) },
	} {
		if err := do(id, other); !errors.Is(err, chat.ErrNotYours) {
			t.Errorf("%s of another user's session: %v", name, err)
		}
		if err := do(scheduled, x.owner); !errors.Is(err, chat.ErrSchedule) {
			t.Errorf("%s of a schedule's session: %v", name, err)
		}
	}
	if err := x.cs.Tick(x.ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT count(*) FROM ao.chats WHERE id=$1 AND ended_at IS NULL AND title='Daily'`, scheduled); n != 1 {
		t.Error("the timer touched a schedule's session")
	}

	label := func() string {
		ss, err := x.cs.Sessions(x.ctx, "deputy-owner", x.owner, "")
		if err != nil || len(ss) != 2 || ss[1].ID != id {
			t.Fatal(ss, err)
		}
		return ss[1].Label
	}
	if err := x.cs.Rename(x.ctx, id, x.owner, "  Release  2.2 "); err != nil || label() != "Release 2.2" {
		t.Errorf("renamed to %q: %v", label(), err)
	}
	if err := x.cs.Rename(x.ctx, id, x.owner, strings.Repeat("é", 81)); err == nil || label() != "Release 2.2" {
		t.Errorf("a name of 81 characters: %q %v", label(), err)
	}
	if err := x.cs.Rename(x.ctx, id, x.owner, "  "); err != nil || label() != "Plan the release" {
		t.Errorf("an empty name shows the first words: %q %v", label(), err)
	}
}

func TestStopEndsWhatIsStartingRunningAndWaiting(t *testing.T) {
	for _, state := range []string{"starting", "running"} {
		t.Run(state, func(t *testing.T) {
			x := newLife(t)
			x.l.prepare, x.l.hold = state == "starting", state == "running"
			id, _, err := x.cs.Start(x.ctx, "deputy-owner", x.owner, "k1", "Take your time")
			if err != nil {
				t.Fatal(err)
			}
			x.await("the "+state+" run", `SELECT count(*) FROM ao.runs WHERE chat_id=$1 AND status=$2`, id, state)
			if _, _, err := x.cs.Send(x.ctx, id, x.owner, "k2", "And then this"); err != nil {
				t.Fatal(err)
			}
			if err := x.cs.Delete(x.ctx, id, x.owner); !errors.Is(err, chat.ErrBusy) {
				t.Errorf("delete with work under way: %v", err)
			}
			if err := x.cs.End(x.ctx, id, x.owner); !errors.Is(err, chat.ErrBusy) {
				t.Errorf("end with work under way: %v", err)
			}
			if err := x.cs.Stop(x.ctx, id, x.owner); err != nil {
				t.Fatal(err)
			}
			x.cs.Wait()
			ms, err := x.cs.Messages(x.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			lines := 0
			for _, m := range ms {
				if m.Pending {
					t.Errorf("still pending: %q", m.Body)
				}
				if m.Stopped && m.Body == "Stopped by the-owner." {
					lines++
				}
			}
			if lines != 2 || len(ms) != 4 {
				t.Errorf("want one stopped line for the run and one for the message waiting: %+v", ms)
			}
			if n := x.count(`SELECT count(*) FROM ao.runs WHERE chat_id=$1 AND status<>'cancelled'`, id); n != 0 {
				t.Errorf("%d runs are not cancelled", n)
			}
			if busy, _ := x.cs.Busy(x.ctx, id); busy {
				t.Error("still busy")
			}
			if err := x.cs.Delete(x.ctx, id, x.owner); err != nil {
				t.Errorf("delete after Stop: %v", err)
			}
		})
	}
}

func TestASessionEndsOnceAndItsEndFunctionsAreTriedUntilTheySucceed(t *testing.T) {
	x := newLife(t)
	calls, fail := 0, true
	x.cs.OnEnd = []chat.Ender{{Name: "keys", Do: func(context.Context, int64) error {
		calls++
		if fail {
			return errors.New("not now")
		}
		return nil
	}}}
	id := x.start("k1", "Hello")
	if err := x.cs.End(x.ctx, id, x.owner); err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
	if _, _, err := x.cs.Send(x.ctx, id, x.owner, "k2", "Again"); err == nil || !strings.Contains(err.Error(), "keys") {
		t.Errorf("writing while the session is not closed up: %v", err)
	}
	if err := x.cs.Delete(x.ctx, id, x.owner); err == nil || x.count(`SELECT count(*) FROM ao.chats WHERE id=$1`, id) != 1 {
		t.Errorf("deleted before the end function succeeded: %v", err)
	}
	fail = false
	before := calls
	if err := x.cs.Tick(x.ctx); err != nil || calls != before+1 {
		t.Fatal(calls, err)
	}
	if err := x.cs.Tick(x.ctx); err != nil || calls != before+1 {
		t.Errorf("called again after it succeeded: %d %v", calls, err)
	}
	if _, _, err := x.cs.Send(x.ctx, id, x.owner, "k3", "Once more"); err != nil {
		t.Fatal(err)
	}
	x.cs.Wait()
	if x.count(`SELECT count(*) FROM ao.chats WHERE id=$1 AND ended_at IS NULL`, id) != 1 {
		t.Error("writing did not open the session again")
	}

	// the timer: 0 is never, then idle sessions end, then ended ones are deleted
	x.exec(`UPDATE ao.messages SET created_at=now()-interval '25 hours' WHERE chat_id=$1`, id)
	x.exec(`UPDATE ao.chats SET created_at=now()-interval '25 hours' WHERE id=$1`, id)
	x.exec(`INSERT INTO ao.settings(key, value) VALUES ('session_idle_hours','0') ON CONFLICT (key) DO UPDATE SET value=excluded.value`)
	before = calls
	if err := x.cs.Tick(x.ctx); err != nil || calls != before {
		t.Fatal("ended with the timer off", calls, err)
	}
	x.exec(`UPDATE ao.settings SET value='24' WHERE key='session_idle_hours'`)
	if err := x.cs.Tick(x.ctx); err != nil || calls != before+1 {
		t.Fatal(calls, err)
	}
	if x.count(`SELECT count(*) FROM ao.chats WHERE id=$1 AND ended_why='idle' AND ended_by IS NULL`, id) != 1 {
		t.Error("not ended as idle")
	}
	x.exec(`UPDATE ao.chats SET ended_at=now()-interval '3 days' WHERE id=$1`, id)
	x.exec(`INSERT INTO ao.settings(key, value) VALUES ('session_delete_days','0') ON CONFLICT (key) DO UPDATE SET value=excluded.value`)
	if err := x.cs.Tick(x.ctx); err != nil || x.count(`SELECT count(*) FROM ao.chats WHERE id=$1`, id) != 1 {
		t.Fatal("deleted with deletion off", err)
	}
	x.exec(`UPDATE ao.settings SET value='2' WHERE key='session_delete_days'`)
	if err := x.cs.Tick(x.ctx); err != nil || x.count(`SELECT count(*) FROM ao.chats WHERE id=$1`, id) != 0 {
		t.Fatal("not deleted", err)
	}
	if calls != before+1 {
		t.Errorf("the delete called the end function again after it succeeded: %d", calls-before)
	}
	if x.count(`SELECT count(*) FROM ao.history WHERE action='chat.deleted' AND actor_id=$1`, x.system) != 1 {
		t.Error("the history does not name the system")
	}
}

// Every table of the app is searched for the marker, so a new table that copies what was said fails here.
func (x *life) holding(marker string) (found []string) {
	x.t.Helper()
	rows, err := x.cs.R.DB.Query(x.ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema='ao' AND table_type='BASE TABLE' ORDER BY 1`)
	if err != nil {
		x.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		x.t.Fatal(err)
	}
	for _, tb := range tables {
		if x.count(`SELECT count(*) FROM `+pgx.Identifier{"ao", tb}.Sanitize()+` t WHERE t::text LIKE '%'||$1||'%'`, marker) > 0 {
			found = append(found, tb)
		}
	}
	return found
}

func TestDeleteLeavesNothingThatWasSaid(t *testing.T) {
	x := newLife(t)
	const marker = "zebra-marker-41"
	x.cs.Research = &chat.Research{R: x.cs.R, V: newFakeVols()}
	x.l.fake.vols = newFakeVols()
	x.l.fake.answer = "My answer says " + marker
	id := x.start("k1", "Remember "+marker, up("shot.png", png))
	var run int64
	x.scan(&run, `SELECT id FROM ao.runs WHERE chat_id=$1`, id)
	x.exec(`INSERT INTO ao.log_lines(run_id, seq, text) VALUES ($1, 9001, $2)`, run, "log "+marker)
	x.exec(`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, args_redacted) VALUES ($1,'memory','recall','read',true,jsonb_build_object('query',$2::text))`, run, marker)
	x.exec(`UPDATE ao.runs SET result=jsonb_build_object('summary',$2::text), recall_md=$2, plan=jsonb_build_object('p',$2::text), received=jsonb_build_object('r',$2::text) WHERE id=$1`, run, marker)
	if _, err := x.cs.Research.Ask(x.ctx, run, "Look up "+marker); err != nil {
		t.Fatal(err)
	}
	x.cs.Wait()
	if len(x.holding(marker)) < 4 {
		t.Fatalf("the session does not hold the marker to begin with: %v", x.holding(marker))
	}
	var sum string
	x.scan(&sum, `SELECT a.sha256 FROM ao.artifacts a JOIN ao.message_attachments p ON p.artifact_id=a.id`)
	if _, err := os.Stat(x.cs.Files.Path(sum)); err != nil {
		t.Fatal(err)
	}
	runs := x.count(`SELECT count(*) FROM ao.runs`)

	if err := x.cs.Delete(x.ctx, id, x.owner); err != nil {
		t.Fatal(err)
	}
	if f := x.holding(marker); len(f) != 0 {
		t.Errorf("what was said is still in %v", f)
	}
	if x.count(`SELECT count(*) FROM ao.chats WHERE id=$1`, id) != 0 || x.count(`SELECT count(*) FROM ao.runs`) != runs {
		t.Error("the session's row stayed, or a run record went")
	}
	if n := x.count(`SELECT count(*) FROM ao.runs WHERE log_deleted_at IS NOT NULL AND status='ok'`); n != runs {
		t.Errorf("%d of %d runs say their log was deleted", n, runs)
	}
	if _, err := os.Stat(x.cs.Files.Path(sum)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the picture is still in place: %v", err)
	}
	if _, err := os.Stat(filepath.Join(x.cs.R.RunDir, "trash", time.Now().UTC().Format("2006-01-02"), "picture-"+sum)); err != nil {
		t.Errorf("the picture is not in the trash: %v", err)
	}
	if err := x.cs.Delete(x.ctx, id, x.owner); !errors.Is(err, chat.ErrNotYours) {
		t.Errorf("a second delete: %v", err)
	}
}

// The timer lists a session and waits for its row. What opened it again meanwhile wins: it is neither ended nor deleted.
func TestTheTimerLeavesASessionOpenedAgainSinceItListedIt(t *testing.T) {
	x := newLife(t)
	id := x.start("k1", "Hello")
	held := func(change string) {
		t.Helper()
		tx, err := x.cs.R.DB.Begin(x.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(x.ctx)
		if _, err := tx.Exec(x.ctx, `SELECT 1 FROM ao.chats WHERE id=$1 FOR UPDATE`, id); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- x.cs.Tick(x.ctx) }()
		x.await("the timer to wait for the row", `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`)
		if _, err := tx.Exec(x.ctx, change, id); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(x.ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if x.count(`SELECT count(*) FROM ao.chats WHERE id=$1 AND ended_at IS NULL`, id) != 1 || x.count(`SELECT count(*) FROM ao.messages WHERE chat_id=$1`, id) == 0 {
			t.Fatal("the timer took a session that was opened again")
		}
	}
	x.exec(`UPDATE ao.chats SET ended_at=now()-interval '40 days', ended_why='idle' WHERE id=$1`, id)
	held(`UPDATE ao.chats SET ended_at=NULL, ended_why=NULL WHERE id=$1`)

	x.exec(`UPDATE ao.messages SET created_at=now()-interval '25 hours' WHERE chat_id=$1`, id)
	x.exec(`UPDATE ao.chats SET created_at=now()-interval '25 hours' WHERE id=$1`, id)
	held(`UPDATE ao.messages SET created_at=now() WHERE chat_id=$1`)
}

// A stopped run's container lives for its grace time; Delete removes it before it deletes what was said.
func TestDeleteRemovesTheContainerAStoppedRunStillHas(t *testing.T) {
	x := newLife(t)
	id := x.start("k1", "Hello")
	var name string
	x.scan(&name, `SELECT container_name FROM ao.runs WHERE chat_id=$1`, id)
	x.l.fake.inv = []contract.ContainerInfo{{Name: name}, {Name: "of-another-session"}}
	before := len(x.l.fake.removed)
	if err := x.cs.Delete(x.ctx, id, x.owner); err != nil {
		t.Fatal(err)
	}
	if got := x.l.fake.removed[before:]; len(got) != 1 || got[0] != name {
		t.Errorf("removed %v, want %s", got, name)
	}
}
