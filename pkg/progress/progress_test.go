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
	// lines writes "kind|text" lines, all 9 seconds old
	lines := func(l ...string) string {
		var v []string
		for i, x := range l {
			kind, text, _ := strings.Cut(x, "|")
			v = append(v, fmt.Sprintf("($1::bigint,%d,now()-interval '9 seconds','%s','%s')", i+1, kind, strings.ReplaceAll(text, "'", "''")))
		}
		return "INSERT INTO ao.log_lines(run_id,seq,at,kind,text) VALUES " + strings.Join(v, ",")
	}
	const handed = `WITH h AS (UPDATE ao.runs SET result='{"verdict":"pass"}' WHERE id=$1) `
	for i, c := range []struct {
		name    string
		age     int    // seconds since the run started
		setup   string // SQL run with $1 = the run, after it started
		hung    bool
		tag     string
		words   string
		done    bool   // ended with its result taken
		harness string // the run's harness name, when it matters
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
		// background jobs (PAR-248)
		{name: "a turn that ended with a job open is working", age: 10, setup: lines("a|I wait for the build", "step_end|success", "wait|background jobs: 1 open: build")},
		{name: "a job listed before the turn's end is working", age: 10, setup: lines("wait|background jobs: 1 open: build", "a|I wait")},
		{name: "a turn that ended with no job open ends after N", age: 10, hung: true, tag: progress.ProgressTag, words: "no progress for 2 minutes; the turn had ended with no background job open (last: ",
			harness: "claude", setup: lines("a|done", "step_end|success")},
		{name: "Pi reports no jobs, so none is claimed", age: 10, hung: true, tag: progress.ProgressTag, words: "no progress for 2 minutes (last: ", harness: "pi", setup: lines("a|done", "step_end|turn")},
		{name: "quiet in the middle of a turn keeps the words", age: 10, hung: true, tag: progress.ProgressTag, words: "no progress for 2 minutes (last: ", harness: "claude", setup: lines("a|let me think")},
		{name: "a job that ended no longer counts", age: 10, hung: true, tag: progress.ProgressTag, words: "tool failed)", harness: "claude",
			setup: lines("tool|tool failed", "wait|background jobs: 1 open: build", "wait|background jobs: none open")},
		{name: "a job ending during the agent's long call leaves the run alone", age: 10, setup: lines("tool|Bash {}", "wait|background jobs: none open")},
		{name: "a helper's lines and end do not hide the agent's long call", age: 10, setup: lines("tool|Bash {}", "a|helper: done", "wait|background jobs: none open")},
		{name: "a helper's open call counts", age: 10, setup: lines("a|I wait", "tool|helper: Bash {}")},
		{name: "a helper killed in a call does not count", age: 10, hung: true, tag: progress.ProgressTag, words: "helper: Bash {})",
			setup: lines("a|I wait", "wait|background jobs: 1 open: help", "tool|helper: Bash {}", "wait|background jobs: none open")},
		{name: "a run past the horizon with a job open names it", age: 61, hung: true, tag: progress.HorizonTag, words: "ran 1 h without finishing (a background job was still open: serve SECRET-removed and 1 more)",
			setup: lines("a|I wait", "wait|background jobs: 2 open: serve hunter2 | watch")},
		// a result handed in (PAR-248): the run waits for nothing
		{name: "a result handed in, the turn ended, a job left open: ends after N", age: 10, done: true, words: "written nothing of its own for 2 minutes (a background job was still open: serve)",
			setup: handed + lines("wait|background jobs: 1 open: serve", "step_end|success")},
		{name: "a result handed in, the turn ended just now: not yet", age: 10, setup: handed + `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'wait','background jobs: 1 open: serve'), ($1,2,'step_end','success')`},
		// the CLI's lines as recorded (2.1.311): no step_end is written while a background helper is open
		{name: "a result handed in, a helper left open: ends after N", age: 10, done: true, words: "written nothing of its own for 2 minutes (a background job was still open: long helper)",
			setup: handed + lines(`tool|Agent {"description":"long helper","run_in_background":true}`, "wait|background jobs: 1 open: long helper", "tool|result ok", "tool|helper: Bash {}", "a|result handed in")},
		{name: "a result handed in, the agent still in its turn", age: 10, setup: handed + lines("step_end|success", "wait|background jobs: 1 open: serve", "a|one more thing", "tool|Bash {}")},
		{name: "no result, the turn ended, a job open: working", age: 10, setup: `WITH h AS (UPDATE ao.runs SET result='{}' WHERE id=$1) ` + lines("wait|background jobs: 1 open: serve", "step_end|success")},
		{name: "past the horizon with a result handed in", age: 61, done: true, words: "it had run 1 h", setup: handed + lines("a|still working")},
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
			if c.harness != "" {
				if _, err := pool.Exec(ctx, `WITH h AS (INSERT INTO ao.harness_versions(name,version,path,tree_sha256,manifest) SELECT $2::text, 'jobs-'||$1::bigint::text, path, tree_sha256, manifest FROM ao.harness_versions LIMIT 1 RETURNING id)
					UPDATE ao.runs SET harness_version_id=h.id FROM h WHERE ao.runs.id=$1::bigint`, run, c.harness); err != nil {
					t.Fatal(err)
				}
			}
			v, err := progress.Check(ctx, pool, time.Second, run, func(s string) (string, error) { return strings.ReplaceAll(s, "hunter2", "SECRET-removed"), nil })
			if err != nil {
				t.Fatal(err)
			}
			if v.Done != c.done || v.Hung != c.hung || v.Tag != c.tag || !strings.Contains(v.Words, c.words) {
				t.Fatalf("got %+v, want done=%v hung=%v tag=%q words containing %q", v, c.done, c.hung, c.tag, c.words)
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

// What the run page asks: does the run do nothing but wait for a background job, and since when.
func TestARunWaitingForABackgroundJob(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "k-waiting", "ro", "", 990)
	if err != nil {
		t.Fatal(err)
	}
	seq := 0
	add := func(secondsAgo int, kind, text string) {
		t.Helper()
		seq++
		if _, err := pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,at,kind,text) VALUES ($1,$2,now()-make_interval(secs => $3::int),$4,$5)`, run, seq, secondsAgo, kind, text); err != nil {
			t.Fatal(err)
		}
	}
	since := func(secondsAgo int, w progress.Wait) bool {
		d := time.Since(w.Since) - time.Duration(secondsAgo)*time.Second
		return d > -5*time.Second && d < 5*time.Second
	}
	look := func() (progress.Wait, bool) {
		t.Helper()
		w, ok, err := progress.Waiting(ctx, pool, run)
		if err != nil {
			t.Fatal(err)
		}
		return w, ok
	}
	if _, ok := look(); ok {
		t.Fatal("a run with no line waits")
	}
	add(100, "tool", `Bash {"command":"make"}`)
	add(90, "wait", "background jobs: 1 open: old")
	add(80, "wait", "background jobs: none open")
	add(70, "wait", "background jobs: 1 open: build")
	if _, ok := look(); ok {
		t.Fatal("waiting while the agent's own call is open")
	}
	add(60, "tool", "result ok")
	add(50, "a", "I wait")
	if w, ok := look(); !ok || w.Job != "build" || w.More != 0 || !since(50, w) {
		t.Fatalf("after its words: %+v %v", w, ok)
	}
	add(40, "tool", "helper: Bash {}")
	add(30, "wait", "background jobs: 2 open: build | help")
	if w, ok := look(); !ok || w.More != 1 || !since(50, w) {
		t.Fatalf("a helper's call does not end the wait: %+v %v", w, ok)
	}
	add(20, "wait", "background jobs: none open")
	if w, ok := look(); ok {
		t.Fatalf("no job is open: %+v", w)
	}
	add(10, "wait", "background jobs: 1 open: again")
	if w, ok := look(); !ok || !since(10, w) {
		t.Fatalf("a new stretch starts at its first job line: %+v %v", w, ok)
	}
}
