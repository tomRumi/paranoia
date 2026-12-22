package chat_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
)

// An answer is text the database takes, whatever the researcher wrote: one cut where a character's bytes straddle the size limit, or one with a NUL byte, is still the research line of the
// thread (valid UTF-8, no NUL), within the wait and after it; nothing is lost silently (Fable on PR #131: the run ended ok and the thread had only the question).
func TestAnAnswerCutInACharacterOrHoldingANulStillReachesTheThread(t *testing.T) {
	inputs := map[string]string{
		"accented, over the limit": "Á" + strings.Repeat("é", 17000) + " Source: https://example.test/e",
		"a NUL byte":               "before\x00after. Source: https://example.test/n",
	}
	for name, answer := range inputs {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, late %v", name, late), func(t *testing.T) { answerReaches(t, answer, late) })
		}
	}
}

// answerReaches asks once with the researcher answering answer, within the wait or after it, and checks the thread's research line (and, late, what the next turn is told).
func answerReaches(t *testing.T, answer string, late bool) {
	ctx := context.Background()
	x := newResearchSite(t)
	x.f.answer = answer
	chatID, run := x.chatWithRun("k")
	rs := x.rs
	var release chan struct{}
	if late {
		release = make(chan struct{})
		r := *x.rs.R
		r.L = slow{x.f, release}
		rs = &chat.Research{R: &r, V: x.vols, Unit: 40 * time.Millisecond}
		x.pool.Exec(ctx, `UPDATE ao.settings SET value='1' WHERE key='research_wait_minutes'`)
	}
	ans, err := rs.Ask(ctx, run, "Look it up.")
	if late {
		if err != nil || !ans.Pending {
			t.Fatalf("late: %+v %v", ans, err)
		}
		close(release)
		rs.Wait()
	} else if err != nil || !utf8.ValidString(ans.Text) || strings.ContainsRune(ans.Text, 0) || ans.Text == "" {
		t.Errorf("in time: %v, valid %v, NUL %v", err, utf8.ValidString(ans.Text), strings.ContainsRune(ans.Text, 0))
	}
	var body string
	var told *string
	x.pool.QueryRow(ctx, `SELECT body, research_answer FROM ao.messages WHERE chat_id=$1 AND role='system' AND run_id=$2 ORDER BY id DESC LIMIT 1`, chatID, ans.RunID).Scan(&body, &told)
	if !strings.Contains(body, answer[:6]) || !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		t.Errorf("the thread's last research line is %.80q", body)
	}
	if late && (told == nil || !strings.Contains(*told, answer[:6]) || !utf8.ValidString(*told) || strings.ContainsRune(*told, 0)) {
		t.Errorf("what the next turn is told: %v", told)
	}
}

// The janitor lists the volumes before it reads the live workspaces: a workspace opened between the two (its row written as the list is taken) is live by the time the rows are read, so
// its volume stays.
func TestTheJanitorKeepsAVolumeMadeWhileItSweeps(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	chatID, _ := x.chatWithRun("k")
	name := x.rs.ScratchName(chatID)
	x.vols.onList = func() { // a research call opens the chat's workspace right as the janitor lists the volumes
		x.vols.bytes[name] = 0
		x.pool.Exec(ctx, `INSERT INTO ao.research_scratch(chat_id, volume) VALUES ($1,$2)`, chatID, name)
	}
	if err := x.rs.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if !x.vols.has(name) {
		t.Error("the janitor removed the volume of a workspace opened while it swept")
	}
}

// The idle time is never a time cap on a run by the back door: a workspace whose research run is still going is not idle, however long ago the call was, and idle counts from the run's end.
func TestIdleNeverRemovesAWorkspaceUnderALiveRunAndCountsFromItsEnd(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	chatID, run := x.chatWithRun("k")
	release, prep := make(chan struct{}), make(chan struct{})
	r := *x.rs.R
	r.L = slowPrepare{slow{x.f, release}, prep} // the launcher's Prepare (which makes the volume) has not run when the call stops waiting, as under load in CI
	rs := &chat.Research{R: &r, V: x.vols, Unit: 40 * time.Millisecond}
	x.pool.Exec(ctx, `UPDATE ao.settings SET value='1' WHERE key IN ('research_wait_minutes','research_idle_hours')`)
	ans, err := rs.Ask(ctx, run, "A long one.")
	if err != nil || !ans.Pending {
		t.Fatalf("%+v %v", ans, err)
	}
	close(prep)
	waitRunning(t, x.pool, ans.RunID) // the explicit live-run state, set once the launcher has prepared the run
	name := rs.ScratchName(chatID)
	x.pool.Exec(ctx, `UPDATE ao.research_scratch SET last_used=now() - interval '25 hours' WHERE chat_id=$1`, chatID)
	if err := rs.Sweep(ctx); err != nil || !x.vols.has(name) || !rs.Live(ctx, chatID) {
		t.Fatalf("a sweep while the research run is live removed its workspace: %v, volume %v", err, x.vols.has(name))
	}
	close(release)
	rs.Wait()
	if err := rs.Sweep(ctx); err != nil || !x.vols.has(name) {
		t.Fatalf("a sweep right after the run ended removed its workspace: idle must count from the run's end (%v)", err)
	}
	time.Sleep(3 * time.Second) // the idle time here is one "hour" of 60 units: 2.4 s
	if err := rs.Sweep(ctx); err != nil || x.vols.has(name) {
		t.Errorf("the idle workspace stayed after the idle time: %v", err)
	}
}

// slowPrepare is slow with a Prepare held until prep is closed: the research run is still starting (no volume yet) when the call stops waiting.
type slowPrepare struct {
	slow
	prep chan struct{}
}

func (s slowPrepare) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	<-s.prep
	return s.slow.Prepare(ctx, sp)
}
