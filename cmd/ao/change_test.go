package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"agent_orchestrator/pkg/contract"
)

// The card page lists a recorded diff's files from what was kept when the record was written: the names of the diff's files (at most seven kept, all counted), or the record's own
// sentence when it is no diff.
func TestTheDiffsFilesAreNamedOnce(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\nindex 1..2\n+x\ndiff --git a/dir/b c.md b/dir/b c.md\n+y\n"
	for i := 0; i < 8; i++ {
		diff += "diff --git a/f" + string(rune('0'+i)) + " b/f" + string(rune('0'+i)) + "\n"
	}
	n, files := diffFiles(diff)
	if n != 10 || !reflect.DeepEqual(files, []string{"a.go", "dir/b c.md", "f0", "f1", "f2", "f3", "f4"}) {
		t.Errorf("a diff of 10 files: %d, %q", n, files)
	}
	n, files = diffFiles("The card's branch x changes no file against main.\nsecond line")
	if n != 0 || len(files) != 1 || files[0] != "The card's branch x changes no file against main." {
		t.Errorf("no diff: %d, %q", n, files)
	}
	if n, files = diffFiles(strings.Repeat("é", 500)); n != 0 || len([]rune(files[0])) != 200 || !utf8.ValidString(files[0]) {
		t.Errorf("a long sentence is not cut: %d, %d", n, len(files[0]))
	}
}

// fakeCleaner stands in for the broker: it takes the run's one secret out, or does not answer.
type fakeCleaner struct {
	secret string
	fail   bool
	calls  int
}

func (c *fakeCleaner) Redact(_ context.Context, _ string, b []byte) ([]byte, error) {
	c.calls++
	if c.fail {
		return nil, errors.New("the broker does not answer")
	}
	return bytes.ReplaceAll(b, []byte(c.secret), []byte("[redacted]")), nil
}

// The diff's file list is kept cleaned of the run's secrets when it is written; when the broker does not answer nothing is kept, and the next Prepare tries again; once kept it is
// never asked for again.
func TestTheFileListIsKeptCleanOnce(t *testing.T) {
	ctx, pool := seeded(t, "ro", 902)
	secret := plantedSecret(t)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.evidence(card_id, run_id, kind, title, body, created_by) SELECT card_id, id, 'branch_diff', 'Changed files', $1, (SELECT id FROM ao.actors WHERE name='system')
		FROM ao.runs WHERE run_key='k-ro'`, "diff --git a/"+secret+".txt b/"+secret+".txt\n+x\n"); err != nil {
		t.Fatal(err)
	}
	kept := func() []string {
		var f []string
		pool.QueryRow(ctx, `SELECT f.files FROM ao.evidence_files f JOIN ao.evidence e ON e.id=f.evidence_id JOIN ao.runs r ON r.id=e.run_id WHERE r.run_key='k-ro'`).Scan(&f)
		return f
	}
	cl := &fakeCleaner{secret: secret, fail: true}
	sp := contract.WakeSpec{RunKey: "k-ro"}
	if err := recordChange(ctx, pool, nil, cl, sp); err != nil || kept() != nil {
		t.Fatalf("broker down: %v, kept %q", err, kept())
	}
	cl.fail = false
	for i := 0; i < 2; i++ {
		if err := recordChange(ctx, pool, nil, cl, sp); err != nil {
			t.Fatal(err)
		}
	}
	if got := kept(); len(got) != 1 || got[0] != "[redacted].txt" || cl.calls != 2 {
		t.Fatalf("kept %q after %d calls to the broker; want the cleaned name, asked once after the failure", got, cl.calls)
	}
}

// plantedSecret is a value of a secret's shape, kept in testdata/secret.canary (ci/gates/canary.sh leaves .canary files out on purpose).
func plantedSecret(t *testing.T) string {
	b, err := os.ReadFile("testdata/secret.canary")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}
