package contract

import (
	"reflect"
	"testing"
)

// The matrix is the one source of an agent's factory tools: each rw field and each action that is on serves the tools it names, submit_result is always served, and a row that is ro or off serves none.
func TestThePermissionMatrixMapsToFactoryTools(t *testing.T) {
	architect := Perms{Fields: map[string]string{"description": "rw", "criteria_text": "rw", "criteria_grades": "ro"}, Actions: map[string]bool{"ask_owner": true, "create_card": true}}
	want := []string{"submit_result", "ask_owner", "create_card", "write_scope", "add_criterion", "edit_criterion", "delete_criterion"}
	if got := architect.Tools(); !reflect.DeepEqual(got, want) {
		t.Errorf("architect tools:\n got %v\nwant %v", got, want)
	}
	if got := (Perms{}).Tools(); !reflect.DeepEqual(got, []string{"submit_result"}) {
		t.Errorf("an empty matrix still serves submit_result, and only it: %v", got)
	}
	tester := Perms{Fields: map[string]string{"criteria_grades": "rw"}}
	if !tester.Grades() || architect.Grades() {
		t.Error("grades is the criteria_grades right alone")
	}
	if got := tester.Tools(); !reflect.DeepEqual(got, []string{"submit_result"}) {
		t.Errorf("grading is submit_result's `criteria`, not a tool of its own: %v", got)
	}
	if got := (Perms{Actions: map[string]bool{AnyProject: true}}).Tools(); !reflect.DeepEqual(got, []string{"submit_result"}) {
		t.Errorf("create_card_any_project is create_card's project argument, not a tool of its own: %v", got)
	}
	merged := Perms{Fields: map[string]string{"description": "ro"}, Actions: map[string]bool{"ask_owner": true}}.Merge(Perms{Fields: map[string]string{"description": "rw"}})
	if !merged.Rw("description") || !merged.Actions["ask_owner"] {
		t.Errorf("an agent's own rows are laid on the base: %+v", merged)
	}
}

// The refusal names the row that refused, and the agent.
func TestThePermissionRefusalNamesTheRow(t *testing.T) {
	p := Perms{Fields: map[string]string{"description": "ro", "criteria_text": "rw", "criteria_grades": "ro"}, Actions: map[string]bool{"ask_owner": false, "create_card": true}}
	for tool, want := range map[string]string{
		"write_scope":     "Description is read-only for tester",
		"criteria_grades": "AC pass is read-only for tester",
		"ask_owner":       "Ask the owner is off for tester",
		"add_criterion":   "",
		"create_card":     "",
		AnyProject:        "Create cards in any project is off for tester",
		"submit_result":   "",
	} {
		if got := p.Refusal("tester", tool); got != want {
			t.Errorf("%s: got %q, want %q", tool, got, want)
		}
	}
}
