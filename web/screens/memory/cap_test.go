package memory

import (
	"bytes"
	"strings"
	"testing"

	"agent_orchestrator/pkg/memory"
)

// hms answers at most memory.ListMax notes a call and the page asks once per list: when a project holds more, the page says how many it shows of how many, instead of a count that looks
// complete.
func TestAListCutAtTheCapSaysSo(t *testing.T) {
	tpl := parseTemplates()
	page := func(staged, active memory.Listing) string {
		var b bytes.Buffer
		if err := tpl.ExecuteTemplate(&b, "list", map[string]any{"Slug": "demo", "Staged": staged, "Active": active}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	n := func(k int) []memory.Note { return make([]memory.Note, k) }
	body := page(memory.Listing{Total: 340, Notes: n(memory.ListMax)}, memory.Listing{Total: 3, Notes: n(3)})
	for _, want := range []string{"Staged (200 of 340)", "Showing the newest 200 of 340", "Active (3)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if body = page(memory.Listing{Total: 2, Notes: n(2)}, memory.Listing{}); !strings.Contains(body, "Staged (2)") || strings.Contains(body, " of ") && strings.Contains(body, "newest") {
		t.Errorf("a whole list shows its count alone:\n%s", body)
	}
	if body = page(memory.Listing{}, memory.Listing{}); !strings.Contains(body, "Staged (0)") {
		t.Errorf("an empty list renders: %s", body)
	}
}
