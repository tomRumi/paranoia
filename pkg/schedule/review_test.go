package schedule_test

import (
	"context"
	"errors"
	"testing"

	"agent_orchestrator/pkg/chat"
	dom "agent_orchestrator/pkg/domain/schedules"
)

// The review's figures go under the owner's prompt; a week with nothing files no card (the model here only answers) and its answer is the task's line; without figures it does not run.
func TestTheReviewFiresItsPromptWithTheFigures(t *testing.T) {
	due := claimed(1)
	due.Duty = dom.DutyReview
	f := &firer{res: func(int) (chat.Result, error) {
		return chat.Result{Status: "ok", Note: "Nothing to report.", RunID: 9}, nil
	}}
	l, q, _ := newLoop(f, due)
	l.Facts = func(context.Context, dom.Claimed) (string, error) { return "No findings.", nil }
	if _, err := l.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.Wait()
	if len(f.texts) != 1 || f.texts[0] != "Do the task.\n\nNo findings." {
		t.Errorf("texts %q", f.texts)
	}
	if r := q.results[1]; len(r) != 1 || r[0].Status != dom.OK || r[0].Note != "Nothing to report." {
		t.Errorf("%+v", r)
	}
	q.due = []dom.Claimed{due}
	l.Facts = func(context.Context, dom.Claimed) (string, error) { return "", errors.New("the database is gone") }
	l.Tick(context.Background())
	l.Wait()
	if r := q.results[1]; len(f.texts) != 1 || r[len(r)-1].Status != dom.Failed {
		t.Errorf("without figures: %q %+v", f.texts, r)
	}
}
