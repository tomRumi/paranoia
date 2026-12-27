package runs_test

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/web/screens/runs"
)

// PAR-248: the run page says when a run only waits for a background job, with the job's description (secrets out) and since when.
func TestTheRunPageSaysTheRunWaitsForABackgroundJob(t *testing.T) {
	ctx := context.Background()
	if !(runs.Line{Kind: "wait", Text: "background jobs: none open"}).Jobs() || (runs.Line{Kind: "wait", Text: "stopping: turn limit"}).Jobs() {
		t.Error("the job lines are told apart from a stop's")
	}
	for _, c := range []struct {
		name, status string
		lines        []string // kind|text
		want         []string // nil: the page says nothing
	}{
		{"waiting", "running", []string{"wait|background jobs: 1 open: build " + canary, "a|I wait for the build.", "step_end|turn ended"}, []string{"build [redacted]</em>"}},
		{"two jobs, helper speaks last", "running", []string{"wait|background jobs: 2 open: build | tests", "a|waiting", "a|helper: still at it"}, []string{"build</em> and 1 more"}},
		{"no job", "running", []string{"a|done", "step_end|turn ended"}, nil},
		{"job ended", "running", []string{"wait|background jobs: 1 open: build", "wait|background jobs: none open", "a|done"}, nil},
		{"foreground call open", "running", []string{"wait|background jobs: 1 open: build", `tool|Bash {"command":"make"}`}, nil},
		{"run ended", "ok", []string{"wait|background jobs: 1 open: build", "a|waiting"}, nil},
	} {
		s := newSite(t)
		if _, err := s.pool.Exec(ctx, `UPDATE ao.runs SET status=$2 WHERE id=$1`, s.run, c.status); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM ao.log_lines WHERE run_id=$1`, s.run); err != nil {
			t.Fatal(err)
		}
		for i, l := range c.lines {
			kind, text, _ := strings.Cut(l, "|")
			if _, err := s.pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,at,kind,text) VALUES ($1,$2,'2026-11-22 11:18:00+00',$3,$4)`, s.run, i+1, kind, text); err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range []string{idPath(s, ""), idPath(s, "/waiting")} {
			code, body := s.get(t, path)
			i := strings.Index(body, `<div id="run-waiting"`)
			if code != 200 || i < 0 {
				t.Fatalf("%s %s: %d, no element", c.name, path, code)
			}
			box := body[i : i+strings.Index(body[i:], "</div>")]
			if polls := strings.Contains(box, "/waiting\""); polls != (c.status == "running") {
				t.Errorf("%s %s: asks again: %v", c.name, path, polls)
			}
			if shown := strings.Contains(box, "Waiting for a background job since 11:18 UTC: "); shown != (c.want != nil) {
				t.Errorf("%s %s: shown %v: %s", c.name, path, shown, box)
			}
			for _, w := range c.want {
				if !strings.Contains(box, w) {
					t.Errorf("%s %s: lacks %q: %s", c.name, path, w, box)
				}
			}
		}
	}
}
