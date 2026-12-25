package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
)

// helperScript stands for the git helper container where none can run (off the box): prepare and takeback do on the host what gitsync.sh does in the container (clone, branch, fetch the
// branch back into the bare repository); every other command (init, diff, pull, push) is the real ops/git/gitsync.sh. The Store, Diff and workBack under test are the real ones.
func helperScript(t *testing.T) string {
	t.Helper()
	real, err := filepath.Abs("../../ops/git/gitsync.sh")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "gitsync.sh")
	body := "#!/bin/sh\ncase \"$1\" in\n" +
		"prepare) [ -e \"$3/.git\" ] || git clone -q \"$2\" \"$3\" || exit 4; git -C \"$3\" checkout -q -B \"$5\" ;;\n" +
		"takeback) git --git-dir=\"$2\" fetch -q \"$3\" \"refs/heads/$5:refs/heads/$5\" && echo \"$5\" ;;\n" +
		"*) exec " + real + " \"$@\" ;;\nesac\n"
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The second reading (recordChangeAfter, asked by workBack when a read-write run has ended): the first record is made when the run starts and cannot show what the run did; the one taken
// after its work is back in the repository does, and the gate judges the card by the newest. A run that committed nothing adds no second row.
func TestWhatARunCommittedIsRecordedAfterItsWorkIsBack(t *testing.T) {
	ctx, pool := seeded(t, "rw", 903)
	gs := &gitsync.Store{Script: helperScript(t), Dir: t.TempDir(), Image: "unused"}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "notes.txt"), []byte("first line\n"), 0o644)
	if err := gs.Init(ctx, "demo", src); err != nil {
		t.Fatal(err)
	}
	var key, uid string
	if err := pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no, c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id WHERE r.run_key='k-rw'`).Scan(&key, &uid); err != nil {
		t.Fatal(err)
	}
	step := &launcher.Step{RunDir: t.TempDir()}
	work := filepath.Join(step.Workspace(contract.WakeSpec{CardUID: uid, Agent: "engineer"}), "work")
	if err := os.MkdirAll(work, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := gs.Prepare(ctx, "demo", key, work, false); err != nil {
		t.Fatal(err)
	}
	if err := recordChange(ctx, pool, gs, nil, contract.WakeSpec{RunKey: "k-rw", Project: "demo", CardKey: key}); err != nil { // the record made when the run starts: nothing changed yet
		t.Fatal(err)
	}
	rows := func() (n int, newest string) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE r.run_key='k-rw' AND e.kind='branch_diff'`).Scan(&n)
		pool.QueryRow(ctx, `SELECT e.body FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE r.run_key='k-rw' AND e.kind='branch_diff' ORDER BY e.id DESC LIMIT 1`).Scan(&newest)
		return
	}
	back := workBack(pool, gs, step, nil)
	if err := back(ctx, "k-rw"); err != nil {
		t.Fatal(err)
	}
	if n, _ := rows(); n != 1 {
		t.Fatalf("a run that committed nothing added a record: %d rows, want 1", n)
	}
	os.WriteFile(filepath.Join(work, "notes.txt"), []byte("first line\nthe change\n"), 0o644)
	for _, a := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "the change"}} {
		if out, err := exec.Command("git", append([]string{"-C", work}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	if err := back(ctx, "k-rw"); err != nil {
		t.Fatal(err)
	}
	if n, newest := rows(); n != 2 || !strings.Contains(newest, "diff --git") || !strings.Contains(newest, "+the change") {
		t.Fatalf("after the run's commit: %d rows, the newest is %q; want a second row holding the diff", n, newest)
	}
	if err := back(ctx, "k-rw"); err != nil {
		t.Fatal(err)
	}
	if n, _ := rows(); n != 2 {
		t.Fatalf("the same reading again added a row: %d", n)
	}
}
