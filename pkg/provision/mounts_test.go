package provision_test

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/provision"
)

// The memory servers are plain rows (migration 0101): what a run is shown of each is the row's list, and the credential of each is a template that names a token this package makes
// (memory.TokensOf). No DB: this is the data the rows are written from.
func TestTheMemoryMountsShowOnlyTheDesignsToolsAndNameTokensThatExist(t *testing.T) {
	ms := provision.Mounts("agent_orchestrator")
	if len(ms) != 3 {
		t.Fatalf("%d mounts", len(ms))
	}
	want := map[string]string{"project_memory": "recall,learn", "agent_memory": "recall,learn,retire", "shared_memory": "recall"}
	scope := map[string]string{"project_memory": "project", "agent_memory": "agent", "shared_memory": "shared"}
	for _, m := range ms {
		if got := strings.Join(m.Tools, ","); got != want[m.Name] {
			t.Errorf("%s shows %q, want %q", m.Name, got, want[m.Name])
		}
		for _, bad := range []string{"verify", "list_memory", "stats", "wiki_read", "fact_add", "feedback"} {
			for _, tool := range m.Tools {
				if tool == bad {
					t.Errorf("%s shows %s to a run", m.Name, bad)
				}
			}
		}
		// resolve the template for a run of agent engineer in project demo; the vault entry and field must be one TokensOf makes for the scope
		r := strings.NewReplacer("{project}", "demo", "{agent}", "engineer")
		path, field := r.Replace(m.Path), r.Replace(m.Field)
		ns := strings.TrimPrefix(path, "agent_orchestrator/memory/")
		if !memory.ValidNamespace(ns) {
			t.Errorf("%s: %q is not a namespace", m.Name, ns)
		}
		found := false
		for _, tk := range memory.TokensOf(scope[m.Name], "engineer") {
			found = found || tk.Field == field
		}
		if !found {
			t.Errorf("%s: no token %q in the %s namespace", m.Name, field, scope[m.Name])
		}
		if m.Note == "" || !strings.Contains(m.Note, "leave `project` out") {
			t.Errorf("%s: the note must say the project is the token's", m.Name)
		}
	}
}
