package agents

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

func TestCleanText(t *testing.T) {
	if got := CleanText("  a\r\nb \n"); got != "a\nb" {
		t.Fatalf("%q", got)
	}
}

func TestPermsFormKeepsWhatItDoesNotCarry(t *testing.T) {
	prev := contract.Perms{Fields: map[string]string{"description": "rw"}, Actions: map[string]bool{"create_card": true}}
	got := PermsForm{Fields: map[string]string{"criteria_text": "rw", "criteria_grades": "weird"}, Actions: map[string][]string{"create_card": {"off"}}}.Apply(prev)
	if got.Fields["description"] != "rw" || got.Fields["criteria_text"] != "rw" || got.Fields["criteria_grades"] != "ro" || got.Actions["create_card"] {
		t.Fatalf("%+v", got)
	}
}

func TestParseSkills(t *testing.T) {
	got, err := ParseSkills("a, b\nc a")
	if err != nil || len(got) != 3 {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := ParseSkills(""); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("an empty field is an empty list: %#v %v", got, err)
	}
}

func TestAnAgentNameIsLowerCaseWordsWithDashes(t *testing.T) {
	for _, ok := range []string{"writer", "doc-writer", "a1", "qa-2-bot"} {
		if err := CheckName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Writer", "the writer", "-x", "x-", "a--b", "1abc", "a_b", "ä", strings.Repeat("a", 41)} {
		if err := CheckName(bad); err == nil {
			t.Errorf("%q is refused", bad)
		}
	}
}
