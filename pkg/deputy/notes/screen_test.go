package notes_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/screen"
)

func away(reason string) screen.Answer {
	return screen.Answer{Outcome: screen.Unscreened, Reason: reason}
}

func (r *rig) queued() string {
	return r.str(`SELECT string_agg(status||' '||screen_tries||' '||screen, ',' ORDER BY id) FROM ao.proposals`)
}

func (r *rig) waiting(id int64) string {
	return r.str(`SELECT waiting FROM ao.proposals WHERE id=$1`, id)
}

// PAR-245 A1, A4: a screen that cannot be asked costs no try, is asked once per pass, and nothing unscreened is decided or written.
func TestScreenAwayMakesNotesWait(t *testing.T) {
	r := newRig(t)
	down := true
	screenIt := r.loop.Screen
	r.loop.Screen = func(ctx context.Context, text string) (screen.Answer, error) {
		a, err := screenIt(ctx, text)
		if down {
			return screen.Answer{}, errors.New("the broker's admin socket does not answer: connection refused")
		}
		return a, err
	}
	var ids []int64
	for _, s := range []string{"one", "two", "three"} {
		ids = append(ids, r.note("learn", `{"text":"`+s+`"}`))
	}
	for i := 1; i <= 20; i++ {
		r.pass(1)
		if len(r.screened) != i {
			t.Fatalf("pass %d: the screen was asked %d times", i, len(r.screened))
		}
	}
	if got := r.queued(); got != "queued 0 ,queued 0 ,queued 0 " {
		t.Fatalf("after 20 passes: %q", got)
	}
	for _, id := range ids {
		if got := r.waiting(id); !strings.Contains(got, "connection refused") {
			t.Errorf("note %d waits for %q", id, got)
		}
	}
	if len(r.asked) != 0 || len(r.sent) != 0 || r.thread() != "" {
		t.Fatalf("unscreened notes went on: asked %q, sent %q, thread %q", r.asked, r.sent, r.thread())
	}
	down, r.screened = false, nil
	r.pass(1)
	if len(r.screened) != 3 || len(r.sent) != 3 {
		t.Errorf("after the screen is back: %d screened, sent %q", len(r.screened), r.sent)
	}
	if got := r.str(`SELECT string_agg(waiting, '') FROM ao.proposals`); got != "" {
		t.Errorf("still waits: %q", got)
	}
}

// PAR-245 A2: any answer without the unscorable field is a wait, whatever its words.
func TestScreenAnswerWithoutTheFieldIsAWait(t *testing.T) {
	for _, reason := range []string{"context deadline exceeded", "no provider is chosen for the scorer", "the scorer did not answer", "the scorer answered HTTP 401",
		"the scorer answered HTTP 429", "the scorer answered HTTP 500", "the text is too large", ""} {
		r := newRig(t)
		r.answer = func(string) screen.Answer { return away(reason) }
		id := r.note("learn", `{"text":"x"}`)
		r.pass(3)
		if got := r.queued(); got != "queued 0 " || r.waiting(id) == "" || len(r.asked)+len(r.sent) != 0 {
			t.Errorf("%q: %q, waiting %q, %d asked, %d sent", reason, got, r.waiting(id), len(r.asked), len(r.sent))
		}
	}
}

// PAR-245 A1: the note that always waits does not stop the others. Review R-366: the whole reason is compared, and a long wait is asked less often.
func TestScreenStuckNoteStopsNoOtherAndIsAskedLessOften(t *testing.T) {
	r := newRig(t)
	r.loop.Pause = time.Hour
	code := "500"
	r.answer = func(s string) screen.Answer {
		if strings.Contains(s, "stuck") {
			return away("the scorer answered HTTP " + code)
		}
		return screen.Answer{Outcome: screen.Scored}
	}
	stuck := r.note("learn", `{"text":"stuck"}`)
	r.note("learn", `{"text":"fine"}`)
	r.pass(2)
	if got := strings.Join(r.sent, ","); got != "fine" {
		t.Fatalf("sent %q", got)
	}
	code = "401"
	r.pass(1)
	if got := r.waiting(stuck); !strings.Contains(got, "401") {
		t.Errorf("waits for %q", got)
	}
	r.screened = nil
	r.pass(60)
	if n := len(r.screened); n < 20 || n > 30 {
		t.Errorf("asked %d more times in 60 passes", n)
	}
	r.screened = nil
	r.note("learn", `{"text":"later"}`)
	r.pass(1)
	if len(r.screened) != 1 || !strings.Contains(r.screened[0], "later") || len(r.sent) != 2 {
		t.Errorf("a later note: screened %q, sent %q", r.screened, r.sent)
	}
	r.loop.Pause, r.screened = 0, nil
	r.pass(1)
	if len(r.screened) != 1 {
		t.Errorf("after the pause the stuck note is asked %d times", len(r.screened))
	}
}

// PAR-245 A3: a text that cannot be scored is dropped after two tries, and says why.
func TestScreenUnscorableTextIsDroppedAfterTwoTries(t *testing.T) {
	r := newRig(t)
	r.answer = func(string) screen.Answer {
		return screen.Answer{Outcome: screen.Unscreened, Reason: "the scorer answered HTTP 422", Unscorable: true}
	}
	r.note("learn", `{"text":"x"}`)
	r.pass(1)
	if got := r.queued(); got != "queued 1 " {
		t.Fatalf("after one pass: %q", got)
	}
	r.pass(2)
	if got := r.queued(); got != "dropped 2 unscreened" || len(r.screened) != 2 || len(r.asked)+len(r.sent) != 0 {
		t.Fatalf("%q, screened %d, asked %d, sent %d", got, len(r.screened), len(r.asked), len(r.sent))
	}
	want := "clef could not screen it (the scorer answered HTTP 422)"
	if got := r.str(`SELECT result FROM ao.proposals`); !strings.Contains(got, want) || !strings.Contains(r.thread(), want) {
		t.Errorf("result %q, thread %q", got, r.thread())
	}
}

// PAR-245 A6: the wait is in the database, so a restart, also one in the middle of a call, changes nothing.
func TestScreenWaitSurvivesARestart(t *testing.T) {
	r := newRig(t)
	r.answer = func(string) screen.Answer { return away("the scorer did not answer") }
	id := r.note("learn", `{"text":"x"}`)
	r.pass(2)
	ctx, cancel := context.WithCancel(context.Background())
	screenIt := r.loop.Screen
	r.loop.Screen = func(context.Context, string) (screen.Answer, error) {
		cancel()
		return screen.Answer{}, context.Canceled
	}
	r.loop.Pass(ctx)
	r.loop.Screen = screenIt
	if err := r.loop.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.queued(); got != "queued 0 " || r.waiting(id) != "the scorer did not answer" {
		t.Errorf("after a restart: %q, waiting %q", got, r.waiting(id))
	}
	r.pass(2)
	if got := r.queued(); got != "queued 0 " {
		t.Errorf("after more passes: %q", got)
	}
}
