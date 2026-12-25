package schedule_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/chat"
)

// The last outcome of a task is the start of the agent's answer, shown as text: its Markdown marks are taken off while the lines still stand.
func TestTheOutcomeOfAScheduledTaskIsPlainWords(t *testing.T) {
	f := &firer{res: func(int) (chat.Result, error) {
		return chat.Result{Status: "ok", Note: "# Report\n\n- **3** images are [current](/health)\n- `none` failed", RunID: 1}, nil
	}}
	l, q, _ := newLoop(f, claimed(1))
	if _, err := l.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.Wait()
	if got, want := q.results[1][0].Note, "Report 3 images are current none failed"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
