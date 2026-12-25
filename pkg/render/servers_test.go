package render

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// What a session's turn is told of a target says what a call can do there: nothing is changed on a read-only one, or by a read-only run (PAR-110).
func TestSessionTextSaysWhenATargetIsReadOnly(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	r := &Renderer{Pool: pool}
	const grant = `{"session_chat":1,"servers":[{"name":"live","access":true,"target":true,"read_only":true},{"name":"test","access":true,"target":true}]}`
	const ro, rw = "(a target, read only: only tools that read)", "(a target: calls may change it)"
	for mode, want := range map[string][]string{"rw": {"- live " + ro, "- test " + rw}, "ro": {"- live " + ro, "- test " + ro}} {
		got, err := r.sessionText(ctx, &run{Slug: "demo", Mode: mode, GrantRaw: []byte(grant)})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("a %s run is not told %q:\n%s", mode, w, got)
			}
		}
	}
}
