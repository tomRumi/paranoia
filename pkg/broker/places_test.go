package broker

import (
	"os"
	"strings"
	"testing"
)

// PAR-298: a place an agent hands in is a file name and line numbers or the whole result is refused, and the step before the first writing one does not finish without them.
// (DB test: runs on the box.)
func TestPlacesAreAFileNameAndLineNumbersOrTheResultIsRefused(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.pool.Exec(ctxB, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='check' ORDER BY wv.id DESC LIMIT 1),
		node_id='n3', head_sha=repeat('a',40) WHERE id=$1`, w.runID)
	w.serve()
	cs := w.session("factory")
	submit := func(extra map[string]any) string {
		t.Helper()
		args := map[string]any{"verdict": "done", "summary": "scoped"}
		for k, v := range extra {
			args[k] = v
		}
		res, err := callTool(t, cs, "submit_result", args)
		if err != nil {
			return err.Error()
		}
		if res.IsError {
			return textOf(res)
		}
		return ""
	}
	for _, bad := range []string{"../x", "/etc/passwd", "-x", ".git/config", "a\nb", "f:a[$(touch PWNED)]", "f:" + strings.Repeat("9", 30), strings.Repeat("p", 100000)} {
		if out := submit(map[string]any{"places": []string{"ok.txt", bad}}); out == "" {
			t.Errorf("the place %.40q was recorded", bad)
		}
	}
	if out := submit(nil); !strings.Contains(out, `"path:N-M"`) {
		t.Errorf("a result without places must be refused with the form: %q", out)
	}
	if v := w.q(`(SELECT coalesce(result->>'verdict','') FROM ao.runs WHERE id=$1)`, w.runID); v != "" {
		t.Fatalf("a refused result was recorded: %q", v)
	}
	if out := submit(map[string]any{"places": []string{"x$(touch PWNED)", "pkg/a.go:3-9"}}); out != "" {
		t.Fatalf("plain places were refused: %s", out)
	}
	if v := w.q(`(SELECT result->'places'->>0 FROM ao.runs WHERE id=$1)`, w.runID); v != "x$(touch PWNED)" {
		t.Errorf("the name is kept as it was given: %q", v)
	}
	if _, err := os.Stat("PWNED"); !os.IsNotExist(err) {
		t.Error("a place was run")
	}
}
