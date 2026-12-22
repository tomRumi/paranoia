package broker

import (
	"fmt"
	"strings"
	"testing"
)

// The arguments of a factory tool are held to the schema the tool declares: a title of 300,000 characters is not stored (cause: the schemas were advertised and never checked).
func TestFactoryArgumentsAreHeldToTheirSchema(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("factory")
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"create_card", map[string]any{"title": strings.Repeat("x", 300000)}},
		{"create_card", map[string]any{"title": 5}},
		{"submit_result", map[string]any{"verdict": strings.Repeat("v", 41)}},
		{"submit_result", map[string]any{"summary": "no verdict"}},
		{"ask_owner", map[string]any{"question": "q", "options": []string{"1", "2", "3", "4", "5", "6", "7"}}},
		{"attach_evidence", map[string]any{"kind": "not-a-kind", "title": "t"}},
	} {
		res, err := callTool(t, cs, c.tool, c.args)
		if err == nil && !res.IsError {
			t.Errorf("%s with %.60v was accepted", c.tool, fmt.Sprint(c.args))
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.cards WHERE length(title) > 200)`); n != "0" {
		t.Errorf("%s oversized titles are stored", n)
	}
	if v := w.q(`(SELECT coalesce(result::text,'') FROM ao.runs WHERE id=$1)`, w.runID); v != "" {
		t.Errorf("a refused submit_result left a result: %s", v)
	}
	if res, err := callTool(t, cs, "create_card", map[string]any{"title": "fine"}); err != nil || res.IsError {
		t.Fatalf("a call within its schema was refused (control): %v %v", err, res)
	}
}
