package progress_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/progress"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The owner's two limits of a run (fn-must M4), on a real database: the rule reads the run's log lines, its tool calls and its age as the engine's look does. A "minute" is a second here
// (unit), so an hour is 60 s. N (no_progress_minutes) is 2, H (run_horizon_hours) is 1.
func TestTheTwoLimitsOfARun(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.settings SET value='2' WHERE key='no_progress_minutes'; UPDATE ao.settings SET value='1' WHERE key='run_horizon_hours'`); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		name  string
		age   int    // seconds since the run started
		setup string // SQL run with $1 = the run, after it started
		hung  bool
		tag   string
		words string
	}{
		{name: "a quiet run past N ends", age: 10, hung: true, tag: progress.ProgressTag, words: "no progress for 2 minutes"},
		{name: "a run with a fresh log line goes on", age: 10, setup: `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'t','thinking')`},
		{name: "an open tool call in the broker counts as progress", age: 10,
			setup: `INSERT INTO ao.tool_calls(run_id,server,tool,class,allowed,status,at) VALUES ($1,'target','read_page','read',true,'sent',now()-interval '9 seconds')`},
		{name: "a tool call the log shows started and not ended counts as progress", age: 10,
			setup: `INSERT INTO ao.log_lines(run_id,seq,at,kind,text) VALUES ($1,1,now()-interval '9 seconds','tool','Bash')`},
		{name: "a tool call that ended long ago is no progress", age: 10, hung: true, tag: progress.ProgressTag, words: "no progress for 2 minutes",
			setup: `INSERT INTO ao.log_lines(run_id,seq,at,kind,text) VALUES ($1,1,now()-interval '9 seconds','tool','Bash ok')`},
		{name: "a run past the horizon ends, though it makes progress", age: 61, hung: true, tag: progress.HorizonTag, words: "ran 1 h without finishing",
			setup: `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'t','still working')`},
	} {
		t.Run(c.name, func(t *testing.T) {
			run, _, err := dbtest.InsertRun(ctx, pool, fmt.Sprintf("k-progress-%d", i), "ro", "", 950+i)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE ao.runs SET status='running', started_at=now()-make_interval(secs => $2::int) WHERE id=$1`, run, c.age); err != nil {
				t.Fatal(err)
			}
			if c.setup != "" {
				if _, err := pool.Exec(ctx, c.setup, run); err != nil {
					t.Fatal(err)
				}
			}
			v, err := progress.Check(ctx, pool, time.Second, run, func(s string) (string, error) { return s, nil })
			if err != nil {
				t.Fatal(err)
			}
			if v.Hung != c.hung || v.Tag != c.tag || !strings.Contains(v.Words, c.words) {
				t.Fatalf("got %+v, want hung=%v tag=%q words containing %q", v, c.hung, c.tag, c.words)
			}
			if c.name == "a quiet run past N ends" {
				if _, err := pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,at,kind,text) VALUES ($1,1,now()-interval '9 seconds','t','held-back words')`, run); err != nil {
					t.Fatal(err)
				}
				v, err = progress.Check(ctx, pool, time.Second, run, func(string) (string, error) { return "", errors.New("vault down") })
				if err != nil || strings.Contains(v.Words, "held-back") || !strings.Contains(v.Words, "not quoted") {
					t.Fatalf("a line whose secrets cannot be checked: %+v %v", v, err)
				}
			}
		})
	}
}
