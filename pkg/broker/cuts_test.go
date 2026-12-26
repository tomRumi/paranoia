package broker

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// A cut through a multi-byte character would make text Postgres refuses, and the row would be lost (PAR-190).
func TestTheCallRowsCutsNeverSplitACharacter(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	lr := w.b.runs[w.key]
	long := "a" + strings.Repeat("é", 700) // every cut at an even byte falls inside a character
	lr.logRefused("cuts", long, "no")
	var row int64
	if err := w.pool.QueryRow(ctxB, `SELECT id FROM ao.tool_calls WHERE run_id=$1 AND server='cuts'`, w.runID).Scan(&row); err != nil {
		t.Fatal("the refusal was not stored: ", err)
	}
	lr.logDone(row, "error", true, 0, nil, long)
	if got := w.q(`(SELECT refusal FROM ao.tool_calls WHERE id=$1)`, row); !strings.HasSuffix(got, "é...") {
		t.Errorf("the reason was not stored: %q", got)
	}
}

func TestACriterionIDIsStoredInOneForm(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the title shows")
	w.pool.Exec(ctxB, `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='reviewer') WHERE id=$1`, w.runID)
	w.serve()
	res, err := callTool(t, w.session("factory"), "submit_result", map[string]any{"verdict": "bug", "summary": "x", "ruled_out": []string{"x"},
		"criteria": []any{map[string]any{"id": "\ta1\n", "grade": "fail", "evidence": "I looked"}}})
	if err != nil || res.IsError {
		t.Fatalf("refused: %v %v", err, res)
	}
	if got := w.q(`(SELECT result->'criteria'->0->>'id' FROM ao.runs WHERE id=$1)`, w.runID); got != "A1" {
		t.Errorf("stored as %q", got)
	}
}

// A connector's refusal and ntfy's are written into a blocked reason and a history row: wherever the cut falls, the database takes the text.
func TestAnAdminErrorIsNeverCutInsideACharacter(t *testing.T) {
	dir, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var words string
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, words, http.StatusBadGateway) }))
	admin, opener := AdminClient{Sock: l.Addr().String()}, &Opener{Admin: l.Addr().String()}
	for pad := range 4 {
		words = strings.Repeat("x", pad) + strings.Repeat("időtúllépés 🙂 ", 400) // longer than any path's limit
		_, call := admin.Call(context.Background(), "demo", "restore_point", nil)
		_, list := admin.Installed(context.Background())
		_, redact := opener.Redact(context.Background(), "k", []byte("t"))
		for _, err := range []error{call, list, redact} {
			if err == nil || !utf8.ValidString(err.Error()) || !strings.HasSuffix(err.Error(), "(cut; the rest is not kept)") {
				t.Errorf("pad %d: %q", pad, err)
			}
		}
	}
}
