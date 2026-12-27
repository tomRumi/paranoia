package notes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/notes"
	"agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/screen"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store/dbtest"
)

// newRun stores a run of the deputy-owner in a chat, as the chat runner would.
func newRun(pool *pgxpool.Pool, chat int64, key, status string) (run int64, err error) {
	err = pool.QueryRow(context.Background(), `INSERT INTO ao.runs(run_key, kind, chat_id, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name, research_marked)
		SELECT $2, 'chat', $1, a.id, $3, 'work', 'ro', a.current_version_id, (SELECT id FROM ao.env_versions LIMIT 1), 'sha256:x', (SELECT id FROM ao.harness_versions LIMIT 1),
		(SELECT id FROM ao.providers ORDER BY id LIMIT 1), 'fake-model', 'low', $2, false FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`, chat, key, status).Scan(&run)
	return run, err
}

type rig struct {
	t       *testing.T
	pool    *pgxpool.Pool
	loop    *notes.Loop
	server  *tools.Server
	session int64
	writer  int64
	// what the fakes saw and do
	screened, asked, sent []string
	verdict               func(text string) (keep, decide bool)
	answer                func(text string) screen.Answer
	sendErr               error
	exit                  int
}

func (r *rig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *rig) str(q string, args ...any) (s string) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), "SELECT coalesce(("+q+")::text,'')", args...).Scan(&s); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
	return s
}

var noteLine = regexp.MustCompile(`(?m)^\{.*\}$`)

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, server: tools.New(tools.Deps{DB: pool}, "tok")}
	r.verdict = func(string) (bool, bool) { return true, true }
	r.answer = func(string) screen.Answer { return screen.Answer{Outcome: screen.Scored, Score: 0.1} }
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, id FROM ao.agents WHERE name='deputy-owner' RETURNING id`).Scan(&r.session); err != nil {
		t.Fatal(err)
	}
	if r.writer, err = newRun(pool, r.session, "chat:writer", "ok"); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE ao.runs SET research_marked=true WHERE id=$1`, r.writer)
	r.loop = &notes.Loop{DB: pool,
		Screen: func(_ context.Context, text string) (screen.Answer, error) {
			r.screened = append(r.screened, text)
			return r.answer(text), nil
		},
		Notes: func(_ context.Context, ns string) ([]memory.Note, error) {
			return []memory.Note{{ID: "ab12cd34-0000", Short: "ab12cd34", Text: "the old text"}}, nil
		},
		Send: func(ctx context.Context, id int64) (string, error) {
			r.sent = append(r.sent, r.str(`SELECT args->>'text' FROM ao.proposals WHERE id=$1 AND status='sending'`, id))
			return "stored", r.sendErr
		},
		Fire:       r.fire,
		Unattended: func(context.Context) (bool, error) { return true, nil },
	}
	return r
}

// fire stands for the chat turn: a run of the deciding chat that answers each note of the message by the tool.
func (r *rig) fire(ctx context.Context, chat, by int64, key, text string) error {
	r.asked = append(r.asked, text)
	run, err := newRun(r.pool, chat, key, "running")
	if err != nil {
		return err
	}
	for _, line := range noteLine.FindAllString(text, -1) {
		var n struct {
			ID   int64          `json:"id"`
			Args map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(line), &n); err != nil {
			return err
		}
		s, _ := n.Args["text"].(string)
		if keep, decide := r.verdict(s); decide {
			if _, err := r.server.Call(ctx, run, "decide_notes", fmt.Sprintf(`{"id":%d,"keep":%v,"reason":"why\nnot"}`, n.ID, keep)); err != nil {
				return err
			}
		}
	}
	r.exec(`UPDATE ao.runs SET status='ok', exit_code=$2, result='"it said"' WHERE id=$1`, run, r.exit)
	return nil
}

func (r *rig) note(tool, args string) (id int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, kind, status) VALUES ($1,$2,'toolserver','agent_memory',$3,$4::jsonb,'note','queued') RETURNING id`,
		r.session, r.writer, tool, args).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) pass(n int) {
	r.t.Helper()
	for range n {
		if err := r.loop.Pass(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) thread() string {
	return r.str(`SELECT string_agg(body, E'\n' ORDER BY id) FROM ao.messages WHERE chat_id=$1 AND memory_note`, r.session)
}

func TestKeptNotesAreSentOnceAndTheThreadSaysWhatBecameOfEach(t *testing.T) {
	r := newRig(t)
	r.verdict = func(s string) (bool, bool) { return s != "drop me", true }
	r.note("learn", `{"text":"keep me"}`)
	r.note("learn", `{"text":"drop me"}`)
	r.note("retire", `{"id":"ab12cd34"}`)
	r.pass(3)
	if len(r.asked) != 1 || len(r.screened) != 3 || len(r.sent) != 2 || r.sent[0] != "keep me" {
		t.Fatalf("asked %d, screened %d, sent %q", len(r.asked), len(r.screened), r.sent)
	}
	for _, want := range []string{"the old text", "research answer", "agent deputy-owner", "keep me"} {
		if !strings.Contains(r.asked[0], want) {
			t.Errorf("the deciding run was not told %q:\n%s", want, r.asked[0])
		}
	}
	if got := r.str(`SELECT string_agg(status||' '||(decided_by=(SELECT id FROM ao.actors WHERE name='deputy-owner'))::text, ', ' ORDER BY id) FROM ao.proposals`); got != "done true, dropped true, done true" {
		t.Errorf("rows %s", got)
	}
	thread := r.thread()
	if strings.Count(thread, "kept and written") != 2 || !strings.Contains(thread, "dropped by the deputy-owner") || !strings.Contains(thread, `as data: "why not"`) || strings.Count(thread, "Memory notes set aside") != 1 {
		t.Errorf("thread:\n%s", thread)
	}
	if got := r.str(`SELECT count(*) FROM ao.runs WHERE chat_id<>$1 AND result IS NOT NULL`, r.session); got != "0" {
		t.Error("the deciding run's answer stayed on its row")
	}
	if got := r.str(`SELECT string_agg(summary, ' ') FROM ao.history WHERE action LIKE 'memory.%'`); got == "" || strings.Contains(got, "keep me") || strings.Contains(got, "why") {
		t.Errorf("history %q", got)
	}
}

func TestClefComesFirst(t *testing.T) {
	r := newRig(t)
	r.answer = func(s string) screen.Answer {
		switch {
		case strings.Contains(s, "bad"):
			return screen.Answer{Outcome: screen.Flagged, Score: 0.9}
		case strings.Contains(s, "noscore"):
			return screen.Answer{Outcome: screen.Unscreened, Reason: "the text is too large", Unscorable: true}
		case strings.Contains(s, "offline"):
			return screen.Answer{Outcome: screen.Off}
		}
		return screen.Answer{Outcome: screen.Scored, Score: 0.1}
	}
	for _, s := range []string{"bad one", "noscore one", "offline one", "clean one"} {
		r.note("learn", `{"text":"`+s+`"}`)
	}
	r.pass(4)
	seen := strings.Join(r.asked, "\n")
	if strings.Contains(seen, "bad one") || strings.Contains(seen, "noscore one") || !strings.Contains(seen, "not screened") || !strings.Contains(seen, "clean one") {
		t.Errorf("the deputy-owner was given:\n%s", seen)
	}
	if got := strings.Join(r.sent, ","); strings.Contains(got, "bad") || strings.Contains(got, "noscore") {
		t.Errorf("sent %s", got)
	}
	for _, want := range []string{"clef marked it suspect", "clef could not screen it (the text is too large); see Settings, Deputy-owner"} {
		if !strings.Contains(r.thread(), want) {
			t.Errorf("thread lacks %q:\n%s", want, r.thread())
		}
	}
}

func TestOnlyTheRunGivenANoteDecidesIt(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	id := r.note("learn", `{"text":"x"}`)
	var chat, run, writing int64
	var err error
	decider := func(key, flags string, marked bool) int64 {
		t.Helper()
		if err := r.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, decides_notes, notes_of) SELECT id, id, $2, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, r.session, marked).Scan(&chat); err != nil {
			t.Fatal(err)
		}
		if run, err = newRun(r.pool, chat, key, "running"); err != nil {
			t.Fatal(err)
		}
		if flags != "" {
			r.exec(`UPDATE ao.runs SET `+flags+` WHERE id=$1`, run)
		}
		r.exec(`UPDATE ao.proposals SET screen='clean', deciding_chat=$2 WHERE id=$1`, id, chat)
		return run
	}
	call := func(run int64, tool, args string) error {
		_, err := r.server.Call(ctx, run, tool, args)
		return err
	}
	keep := fmt.Sprintf(`{"id":%d,"keep":true,"reason":"r"}`, id)
	r.exec(`UPDATE ao.runs SET status='running' WHERE id=$1`, r.writer)
	writing = r.writer
	if call(writing, "decide_notes", keep) == nil {
		t.Error("the writing run decided its own note")
	}
	for i, c := range []struct {
		flags  string
		marked bool
	}{{"open_egress=true", true}, {"writes_held=true", true}, {"research_marked=true", true}, {"attended=true", true}, {"", false}} {
		if call(decider(fmt.Sprint("d", i), c.flags, c.marked), "decide_notes", keep) == nil {
			t.Errorf("a run with %q marked=%v decided", c.flags, c.marked)
		}
	}
	first := decider("first", "", true)
	second := decider("second", "", true)
	if call(first, "decide_notes", keep) == nil {
		t.Error("a late call of an earlier try decided")
	}
	if err := call(second, "list_cards", `{}`); err == nil || !strings.Contains(err.Error(), "decides memory notes") {
		t.Errorf("a deciding run used another tool: %v", err)
	}
	if err := call(second, "decide_notes", keep); err != nil {
		t.Fatal(err)
	}
	if call(second, "decide_notes", keep) == nil {
		t.Error("a note was decided twice")
	}
}

func TestUndecidedIsDroppedAfterTwoRunsAndALimitIsNoTry(t *testing.T) {
	r := newRig(t)
	r.verdict = func(string) (bool, bool) { return false, false }
	r.note("learn", `{"text":"x"}`)
	r.exit = 12
	r.pass(3)
	if got := r.str(`SELECT status||' '||decide_tries FROM ao.proposals`); got != "queued 0" {
		t.Fatalf("after three limited runs: %s", got)
	}
	r.exit, r.asked = 0, nil
	r.pass(3)
	if got := r.str(`SELECT status FROM ao.proposals`); got != "dropped" || len(r.asked) != 2 || len(r.sent) != 0 || !strings.Contains(r.thread(), "did not decide it in two runs") {
		t.Errorf("%s after %d runs: %s", got, len(r.asked), r.thread())
	}
}

func TestNotesWaitWhileNoRunMayStartAndSayWhyOnce(t *testing.T) {
	r := newRig(t)
	may := false
	r.loop.Unattended = func(context.Context) (bool, error) { return may, nil }
	r.note("learn", `{"text":"x"}`)
	r.pass(3)
	if len(r.asked) != 0 || strings.Count(r.thread(), "wait to be decided") != 1 {
		t.Fatalf("%d runs, thread %s", len(r.asked), r.thread())
	}
	may = true
	r.pass(1)
	if len(r.sent) != 1 {
		t.Errorf("sent %q", r.sent)
	}
}

func TestNothingIsLostOrSentTwiceAcrossARestart(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	sending, queued, kept := r.note("learn", `{"text":"was going"}`), r.note("learn", `{"text":"waiting"}`), r.note("learn", `{"text":"kept"}`)
	r.exec(`UPDATE ao.proposals SET status='sending', screen='clean', batch=$2 WHERE id=$1`, sending, sending)
	r.exec(`UPDATE ao.proposals SET screen='clean', batch=$2, deciding_chat=$3 WHERE id=$1`, queued, queued, r.session)
	r.exec(`UPDATE ao.proposals SET status='kept', screen='clean', batch=$2 WHERE id=$1`, kept, sending)
	if err := r.loop.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	r.pass(3)
	if got := strings.Join(r.sent, ","); got != "kept,waiting" && got != "waiting,kept" {
		t.Errorf("sent %q", got)
	}
	if !strings.Contains(r.thread(), "may or may not have arrived") {
		t.Errorf("thread %s", r.thread())
	}
}

func TestAWriteWithAnUnknownOutcomeIsNamedSo(t *testing.T) {
	r := newRig(t)
	r.sendErr = contract.Unknown("the connection was lost: the outcome is UNKNOWN")
	r.note("learn", `{"text":"x"}`)
	r.pass(3)
	if len(r.sent) != 1 || !strings.Contains(r.thread(), "may or may not have arrived") {
		t.Errorf("sent %d, thread %s", len(r.sent), r.thread())
	}
}

// Deleting the writing session takes the deciding chat's copy of its notes with it.
func TestDeletingTheSessionDeletesTheCopies(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.note("learn", `{"text":"x"}`)
	r.pass(1)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := chat.Forget(ctx, tx, r.session); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM ao.chats WHERE notes_of=$1`, r.session).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d deciding chats left, %v", left, err)
	}
}

func TestARowThatCannotBeReadStopsNoOtherNote(t *testing.T) {
	r := newRig(t)
	for _, args := range []string{`["x"]`, `"x"`, `7`} {
		r.note("learn", args)
	}
	r.note("learn", `{"text":"good"}`)
	r.pass(3)
	if got := strings.Join(r.sent, ","); got != "good" {
		t.Errorf("sent %q", got)
	}
	if got := r.str(`SELECT string_agg(status, ',' ORDER BY id) FROM ao.proposals`); got != "dropped,dropped,dropped,done" {
		t.Errorf("rows %s", got)
	}
}

// A lost database connection while a note is being decided or written leaves its row claimed: the next pass takes it up again, no restart needed.
func TestAClaimNobodyHoldsIsReleasedAtTheNextPass(t *testing.T) {
	r := newRig(t)
	decider := func(key, status string) (chat int64) {
		t.Helper()
		if err := r.pool.QueryRow(context.Background(), `INSERT INTO ao.chats(agent_id, created_by, decides_notes, notes_of) SELECT id, id, true, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, r.session).Scan(&chat); err != nil {
			t.Fatal(err)
		}
		if _, err := newRun(r.pool, chat, key, status); err != nil {
			t.Fatal(err)
		}
		return chat
	}
	ended, live := decider("ended", "ok"), decider("live", "running")
	r.exec(`UPDATE ao.runs SET result='"the note"' WHERE chat_id=$1`, ended)
	stranded, going, sending := r.note("learn", `{"text":"stranded"}`), r.note("learn", `{"text":"going"}`), r.note("learn", `{"text":"was going"}`)
	r.exec(`UPDATE ao.proposals SET screen='clean', batch=id, deciding_chat=$2 WHERE id=$1`, stranded, ended)
	r.exec(`UPDATE ao.proposals SET screen='clean', batch=id, deciding_chat=$2 WHERE id=$1`, going, live)
	r.exec(`UPDATE ao.proposals SET status='sending', screen='clean', batch=id WHERE id=$1`, sending)
	r.pass(3)
	if got := strings.Join(r.sent, ","); got != "stranded" {
		t.Errorf("sent %q", got)
	}
	if got := r.str(`SELECT string_agg(status, ',' ORDER BY id) FROM ao.proposals`); got != "done,queued,failed" {
		t.Errorf("rows %s", got)
	}
	if got := r.str(`SELECT count(*) FROM ao.runs WHERE chat_id=$1 AND result IS NOT NULL`, ended); got != "0" {
		t.Error("the run's answer stayed on its row")
	}
	if !strings.Contains(r.thread(), "may or may not have arrived") {
		t.Errorf("thread %s", r.thread())
	}
}

func TestADecidingRunThatCannotStartIsNoTryAndTheThreadSaysWhy(t *testing.T) {
	r := newRig(t)
	id := r.note("learn", `{"text":"keep me"}`)
	// as chat.Chats.Fire when the image is not built: a system line in the chat, no run, no error
	r.loop.Fire = func(ctx context.Context, chat, by int64, key, text string) error {
		r.exec(`INSERT INTO ao.messages(chat_id, role, body, created_by) VALUES ($1,'system','The turn could not start: the image x:2 is not built on this machine; press Build, then send the message again',$2)`, chat, by)
		return nil
	}
	r.pass(4)
	state := func() string {
		return r.str(`SELECT status||' '||decide_tries FROM ao.proposals WHERE id=$1`, id)
	}
	if got := state(); got != "queued 0" {
		t.Fatalf("after turns that never started: %s", got)
	}
	want := "wait to be decided: the deputy-owner's run did not start: the image x:2 is not built on this machine; press Build."
	if got := r.thread(); strings.Count(got, want) != 1 || strings.Count(got, "\n") != 0 {
		t.Errorf("thread:\n%s", got)
	}
	if got := r.str(`SELECT count(*) FROM ao.chats WHERE decides_notes`); got != "0" {
		t.Errorf("%s chats without a run were left", got)
	}
	// a run row that failed before the model ran is no try either
	r.loop.Fire = func(ctx context.Context, chat, by int64, key, text string) error {
		run, err := newRun(r.pool, chat, key, "running")
		r.exec(`UPDATE ao.runs SET status='failed', reason='the run could not start: no room', ended_at=now() WHERE id=$1`, run)
		return err
	}
	r.pass(3)
	if got := state(); got != "queued 0" {
		t.Fatalf("after runs that never started: %s", got)
	}
	if got := r.thread(); strings.Count(got, "no room") != 1 {
		t.Errorf("thread:\n%s", got)
	}
	r.loop.Fire = r.fire
	r.pass(1)
	if got := r.str(`SELECT status FROM ao.proposals WHERE id=$1`, id); got != "done" {
		t.Errorf("once it starts: %q", got)
	}
}

// A server's answer the database would refuse (a zero byte) is cleaned, so the note does not stay "sending".
func TestANoteWithAZeroByteInTheAnswerIsSettled(t *testing.T) {
	r := newRig(t)
	r.sendErr = errors.New("no: a\x00b")
	r.note("learn", `{"text":"x"}`)
	r.pass(3)
	if got := r.str(`SELECT status||' '||result FROM ao.proposals WHERE kind='note'`); got != "failed not written: no: ab" {
		t.Errorf("%q", got)
	}
}

// failingStarts stands for a machine on which no decision run can start: each attempt leaves a run row that failed before the model ran. The loop reads the returned clock.
func (r *rig) failingStarts() (now *time.Time, at *[]int) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now, at = new(time.Time), new([]int)
	*now = start
	r.loop.Pause, r.loop.Now = 5*time.Minute, func() time.Time { return *now }
	r.loop.Fire = func(ctx context.Context, chat, by int64, key, text string) error {
		*at = append(*at, int(now.Sub(start)/time.Minute))
		run, err := newRun(r.pool, chat, key, "running")
		if err != nil {
			return err
		}
		r.exec(`UPDATE ao.runs SET status='failed', reason=$2, ended_at=now() WHERE id=$1`, run, fmt.Sprintf("the run could not start: podman run: exit status 125: ao-run-chat-%d", chat))
		return nil
	}
	return now, at
}

// attemptAfter expects the next attempt exactly d after the last one: a pass one second before it makes none.
func (r *rig) attemptAfter(now *time.Time, at *[]int, d time.Duration) {
	r.t.Helper()
	n := len(*at)
	*now = now.Add(d - time.Second)
	r.pass(1)
	if len(*at) != n {
		r.t.Fatalf("an attempt less than %v after the last, at minutes %v", d, *at)
	}
	*now = now.Add(time.Second)
	r.pass(1)
	if len(*at) != n+1 {
		r.t.Fatalf("no attempt %v after the last, at minutes %v", d, *at)
	}
}

// PAR-246 A1, A2, A4, A5. Two notes in one batch: the pause doubles once for the batch, not once for each note.
func TestThePauseGrowsWhileNoDecisionRunCanStart(t *testing.T) {
	r := newRig(t)
	now, at := r.failingStarts()
	r.note("learn", `{"text":"keep me"}`)
	r.note("learn", `{"text":"keep me too"}`)
	r.pass(1)
	day := now.Add(24 * time.Hour)
	for _, m := range []int{5, 10, 20, 40, 60, 60} {
		r.attemptAfter(now, at, time.Duration(m)*time.Minute)
	}
	for now.Add(time.Hour).Before(day) {
		r.attemptAfter(now, at, time.Hour)
	}
	if got := fmt.Sprint((*at)[:7]); got != "[0 5 15 35 75 135 195]" || len(*at) != 27 {
		t.Errorf("%d attempts at minutes %v", len(*at), *at)
	}
	rows := r.str(`SELECT (SELECT count(*) FROM ao.runs WHERE status='failed')||' '||(SELECT count(*) FROM ao.chats WHERE decides_notes)`)
	if rows != "27 27" {
		t.Errorf("failed runs and sessions: %s", rows)
	}
	notesNow := func() string {
		return r.str(`SELECT string_agg(status||' '||decide_tries, ', ' ORDER BY id) FROM ao.proposals`)
	}
	if got := notesNow(); got != "queued 0, queued 0" {
		t.Errorf("after a day: %s", got)
	}
	if got := r.thread(); strings.Count(got, "did not start") != 1 || strings.Contains(got, "\n") {
		t.Errorf("thread:\n%s", got)
	}
	r.loop.Fire = r.fire
	*now = now.Add(time.Hour)
	r.pass(1)
	if got := notesNow(); got != "done 0, done 0" {
		t.Errorf("once a run can start: %s", got)
	}
}

// PAR-246 A3.
func TestARunWhoseModelRanSetsThePauseBack(t *testing.T) {
	for name, exit := range map[string]int{"undecided": 0, "the model's limit": 12} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			now, at := r.failingStarts()
			failing := r.loop.Fire
			r.verdict, r.exit = func(string) (bool, bool) { return false, false }, exit
			r.note("learn", `{"text":"x"}`)
			r.pass(1)
			r.attemptAfter(now, at, 5*time.Minute)
			r.attemptAfter(now, at, 10*time.Minute)
			r.loop.Fire = func(ctx context.Context, chat, by int64, key, text string) error {
				*at = append(*at, -1)
				return r.fire(ctx, chat, by, key, text)
			}
			r.attemptAfter(now, at, 20*time.Minute)
			r.loop.Fire = failing
			r.attemptAfter(now, at, 5*time.Minute)
			r.attemptAfter(now, at, 5*time.Minute)
			r.attemptAfter(now, at, 10*time.Minute)
		})
	}
}

func TestNoDecisionRunStartsWhilePaused(t *testing.T) {
	r := newRig(t)
	r.exec(`INSERT INTO ao.settings(key, value) VALUES ('paused','true') ON CONFLICT (key) DO UPDATE SET value='true'`)
	r.note("learn", `{"text":"x"}`)
	r.pass(3)
	if len(r.asked) != 0 || !strings.Contains(r.thread(), "paused") {
		t.Fatalf("%d runs, thread %s", len(r.asked), r.thread())
	}
	r.exec(`UPDATE ao.settings SET value='false' WHERE key='paused'`)
	r.pass(1)
	if len(r.sent) != 1 {
		t.Errorf("sent %q", r.sent)
	}
}
