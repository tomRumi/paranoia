package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/runcheck"
)

// PAR-23: the run_check tool from the agent's call to the gate's answer, with a shell script that stands in for podman: it notes what it was asked and runs the command here, under the same
// /usr/bin/timeout, with HOME and TMPDIR moved into the test's directory.

type checkWorld struct {
	*world
	app *runcheck.Runner
	dir string
}

func podmanStandIn(t *testing.T, dir, body string) string {
	p := filepath.Join(dir, "podman")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+dir+"/args\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// newCheckWorld serves a tester's run of a files project and runs the app's runner beside it, its redaction through the broker's admin socket as cmd/ao wires it.
func newCheckWorld(t *testing.T) *checkWorld {
	w := newWorld(t, opts{mode: "rw"})
	envWithLogin(t, w)
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='tester'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='tester') WHERE id=$1`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.runs WHERE id=$1)`, w.runID)
	w.pool.Exec(ctxB, `UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=card_id)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=card_id)||':x' WHERE id=$1`, w.runID)
	w.key = w.q(`(SELECT run_key FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `)`)
	w.serve()
	sock := filepath.Join(t.TempDir(), "a.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go (&Admin{B: w.b}).Serve(ctx, sock)
	waitSock(sock)
	dir := t.TempDir()
	app := &runcheck.Runner{DB: w.pool, Redact: (&Opener{Pool: w.pool, Admin: sock}).Redact,
		Podman: podmanStandIn(t, dir, "shift 8\nexport HOME="+dir+"/home TMPDIR="+dir+"/tmp\nexec \"$@\"\n")}
	return &checkWorld{world: w, app: app, dir: dir}
}

func (w *checkWorld) watch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.app.Watch(ctx, 100*time.Millisecond)
}

func (w *checkWorld) call(t *testing.T, args map[string]any) (string, bool) {
	t.Helper()
	res, err := callTool(t, w.session("factory"), contract.RunCheckTool, args)
	if err != nil {
		return err.Error(), true
	}
	return textOf(res), res.IsError
}

func (w *checkWorld) row() (state, exit, command, output, why string) {
	w.pool.QueryRow(ctxB, `SELECT state, coalesce(exit_code::text,''), command, coalesce(output,''), coalesce(why,'') FROM ao.run_checks ORDER BY id DESC LIMIT 1`).Scan(&state, &exit, &command, &output, &why)
	return
}

// gate asks the gate's own checker for the build gate's "Reviewer ran the checks itself" and for the own look of a files project.
func (w *checkWorld) gate(t *testing.T) []string {
	t.Helper()
	var card int64
	w.pool.QueryRow(ctxB, `SELECT card_id FROM ao.runs WHERE id=$1`, w.runID).Scan(&card)
	tx, err := w.pool.Begin(ctxB)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctxB)
	n := &graph.Node{ID: "n11", Type: graph.Gate}
	n.Cfg.Evidence = graph.EvidenceList{
		{Kind: "reviewer_check", Label: "Reviewer read the target system", Required: true, Check: []byte(`{"server_not":"project_memory","class":"read"}`)},
		{Kind: "reviewer_check", Label: "Reviewer ran the checks itself", Required: true, Check: []byte(`{"artifact_or_step":true}`)},
	}
	m, err := evidence.Checker{}.Check(ctxB, tx, card, n, w.runID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRunCheckFromTheToolCallToTheGate(t *testing.T) {
	w := newCheckWorld(t)
	w.watch(t)
	setCriteria(w.world, "the page works")
	productRecordsTheChange(w.world, aChange)
	pass := map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1}
	submit := func() (string, bool) {
		res, err := callTool(t, w.session("factory"), "submit_result", pass)
		if err != nil {
			return err.Error(), true
		}
		return textOf(res), res.IsError
	}
	if m := w.gate(t); len(m) != 2 {
		t.Fatalf("before any check both entries are missing: %v", m)
	}

	// a failing command is recorded and does not count; the run cannot name another run
	out, isErr := w.call(t, map[string]any{"command": "echo broken >&2; exit 3", "run_id": w.runID + 1000, "run": "other"})
	if state, exit, _, _, _ := w.row(); !isErr {
		if state != "done" || exit != "3" || !strings.Contains(out, "Exit code 3") || !strings.Contains(out, "broken") {
			t.Fatalf("a failing command: %q %q %q", state, exit, out)
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.run_checks WHERE run_id<>` + fmt.Sprint(w.runID) + `)`); n != "0" {
		t.Fatalf("%s records of another run", n)
	}
	if m := w.gate(t); len(m) != 2 {
		t.Fatalf("a failing command counted: %v", m)
	}
	if out, isErr := submit(); !isErr || !strings.Contains(out, "run_check") {
		t.Fatalf("a pass after a failing command: %v %q", isErr, out)
	}

	out, isErr = w.call(t, map[string]any{"command": `echo "home=$HOME tmp=$TMPDIR"; test -d "$TMPDIR" && echo checked`})
	if isErr || !strings.Contains(out, "Exit code 0") || !strings.Contains(out, "checked") {
		t.Fatalf("%v %q", isErr, out)
	}
	args, _ := os.ReadFile(w.dir + "/args")
	container := w.q(`(SELECT container_name FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `)`)
	want := []string{"exec", "--workdir", "/work", "-e", "HOME=/state/home", "-e", "TMPDIR=/state/tmp", container, "/usr/bin/timeout", "-s", "KILL", "600", "/bin/sh", "-c"}
	if got := strings.Split(string(args), "\n"); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("podman was asked:\n%s", args)
	}
	if m := w.gate(t); len(m) != 0 {
		t.Fatalf("the gate after a check with exit code 0: %v", m)
	}
	if out, isErr := submit(); isErr {
		t.Fatalf("a tester's pass after a check with exit code 0: %q", out)
	}
}

func TestRunCheckThatDoesNotEndCountsForNothing(t *testing.T) {
	w := newCheckWorld(t)
	w.app.Limit = time.Second
	w.watch(t)
	for name, c := range map[string]struct{ podman, command, why string }{
		"over the time limit": {"", "sleep 30", "time limit"},
		"container gone":      {"echo 'Error: no such container' >&2; exit 125\n", "true", "exit code 125"},
		"not executable":      {"exit 126\n", "true", "exit code 126"},
		"not found":           {"exit 127\n", "true", "exit code 127"},
	} {
		keep := w.app.Podman
		if c.podman != "" {
			w.app.Podman = podmanStandIn(t, t.TempDir(), c.podman)
		}
		out, isErr := w.call(t, map[string]any{"command": c.command})
		w.app.Podman = keep
		state, exit, _, _, why := w.row()
		if !isErr || state != "unfinished" || exit != "" || !strings.Contains(why, c.why) || !strings.Contains(out, "does not count") {
			t.Errorf("%s: %v %q state=%s exit=%s why=%q", name, isErr, out, state, exit, why)
		}
	}
	if m := w.gate(t); len(m) != 2 {
		t.Fatalf("something unfinished counted: %v", m)
	}
}

func TestRunCheckCutByARestartOrLeftLateIsNeverRunLater(t *testing.T) {
	w := newCheckWorld(t)
	card := w.q(`(SELECT card_id FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `)`)
	insert := func(state, age string) {
		if _, err := w.pool.Exec(ctxB, `INSERT INTO ao.run_checks(run_id,card_id,command,state,created_at) VALUES ($1,$2::bigint,'true',$3,now()-$4::interval)`, w.runID, card, state, age); err != nil {
			t.Fatal(err)
		}
	}
	started := 0
	take := func() {
		if err := w.app.Take(ctxB, func(func()) { started++ }); err != nil {
			t.Fatal(err)
		}
	}
	// the app never took it: it is closed as not started
	insert("asked", "1 hour")
	take()
	if state, _, _, _, why := w.row(); started != 0 || state != "unfinished" || !strings.Contains(why, "did not start") {
		t.Fatalf("a stale request: started %d, %s %q", started, state, why)
	}
	// the run is over
	insert("asked", "0 seconds")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET status='ok' WHERE id=$1`, w.runID)
	take()
	if state, _, _, _, _ := w.row(); started != 0 || state != "unfinished" {
		t.Fatalf("a request of an ended run: started %d, %s", started, state)
	}
	w.pool.Exec(ctxB, `UPDATE ao.runs SET status='running' WHERE id=$1`, w.runID)
	// the app restarts while a command runs
	insert("running", "1 second")
	if err := w.app.Recover(ctxB); err != nil {
		t.Fatal(err)
	}
	if state, exit, _, _, why := w.row(); state != "unfinished" || exit != "" || !strings.Contains(why, "restarted") {
		t.Fatalf("after a restart: %s %s %q", state, exit, why)
	}
	// none of these blocks the next one
	w.watch(t)
	insert("asked", "1 hour")
	if out, isErr := w.call(t, map[string]any{"command": "true"}); isErr {
		t.Fatalf("an old request blocks the next check: %q", out)
	}
}

func TestRunCheckNobodyTakesIsGivenUp(t *testing.T) {
	w := newCheckWorld(t)
	w.b.RunCheckPickup, w.b.RunCheckPoll = 300*time.Millisecond, 50*time.Millisecond
	out, isErr := w.call(t, map[string]any{"command": "true"})
	if !isErr || !strings.Contains(out, "did not start") {
		t.Fatalf("%v %q", isErr, out)
	}
	if out, isErr := w.call(t, map[string]any{"command": "true"}); !isErr || !strings.Contains(out, "one at a time") {
		t.Fatalf("a second command while the first may still start: %v %q", isErr, out)
	}
}

func TestRunCheckStoresNoSecretValue(t *testing.T) {
	w := newCheckWorld(t)
	w.watch(t)
	if out, isErr := w.call(t, map[string]any{"command": "echo " + toolPass}); !isErr || w.q(`(SELECT count(*) FROM ao.run_checks)`) != "0" {
		t.Fatalf("a command that holds a secret: %v %q", isErr, out)
	}
	f := filepath.Join(w.dir, "secret")
	os.WriteFile(f, []byte(toolPass+"\n"), 0o600)
	out, isErr := w.call(t, map[string]any{"command": "cat " + f})
	_, _, _, output, _ := w.row()
	if isErr || strings.Contains(out+output, toolPass) || !strings.Contains(output, "[redacted]") {
		t.Fatalf("%v %q stored %q", isErr, out, output)
	}
	w.app.Redact = func(context.Context, string, []byte) ([]byte, error) { return nil, errors.New("vault down") }
	out, isErr = w.call(t, map[string]any{"command": "cat " + f})
	state, exit, command, output, _ := w.row()
	if !isErr || state != "unfinished" || exit != "" || command != "" || output != "" || strings.Contains(out, toolPass) {
		t.Fatalf("with no redaction nothing is kept: %v %q %s %s %q %q", isErr, out, state, exit, command, output)
	}
}

// Who has the tool is the gate's rule, not the agent's saved permissions: a version saved before the update has it. The brief names it, and the broker's role cannot write how a command ended.
func TestRunCheckIsGivenByTheGatesRule(t *testing.T) {
	for _, c := range []struct {
		agent, node, kind string
		want              bool
	}{
		{"tester", "n13", "files", true}, // the live check of a files project: the pass owes a command
		{"tester", "n13", "web", false},
		{"reviewer", "n7", "files", true},
		{"reviewer", "n7", "web", false}, // a web project's reviewer reads the target through a tool server
		{"reviewer", "n10", "web", true}, // the Build gate reads this step's own check
		{"engineer", "n8", "files", false},
	} {
		w := newWorld(t, opts{mode: "ro", perms: &contract.Perms{}}) // a version saved before the update names no run_check
		w.pool.Exec(ctxB, `UPDATE ao.projects SET evidence=jsonb_build_object('kind',$1::text) WHERE id=(SELECT project_id FROM ao.runs WHERE id=$2)`, c.kind, w.runID)
		gateStep(t, w, c.agent, c.node)
		g, err := BuildGrant(ctxB, w.pool, w.key)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(g.FactoryTools, contract.RunCheckTool); got != c.want {
			t.Errorf("%s at %s of a %s project: run_check given %v, want %v", c.agent, c.node, c.kind, got, c.want)
		}
	}
	w := newWorld(t, opts{mode: "ro"})
	for _, col := range []string{"state", "exit_code", "output", "why"} {
		var ins, upd bool
		if err := w.pool.QueryRow(ctxB, `SELECT has_column_privilege('ao_broker','ao.run_checks',$1,'INSERT'), has_column_privilege('ao_broker','ao.run_checks',$1,'UPDATE')`, col).Scan(&ins, &upd); err == nil && (ins || upd) {
			t.Errorf("ao_broker can write ao.run_checks.%s", col)
		}
	}
}

// A run with open web access makes no factory write; run_check is the one exception (it runs what the agent's shell could).
func TestRunCheckWorksInARunWithOpenEgress(t *testing.T) {
	w := newCheckWorld(t)
	w.watch(t)
	w.pool.Exec(ctxB, `UPDATE ao.runs SET attended=true, open_egress=true WHERE id=$1`, w.runID)
	if out, isErr := w.call(t, map[string]any{"command": "true"}); isErr {
		t.Fatalf("%q", out)
	}
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "pass", "summary": "fine", "ruled_out": []string{"x"}})
	if err == nil && !res.IsError {
		t.Fatal("another factory write passed with open egress")
	}
}
