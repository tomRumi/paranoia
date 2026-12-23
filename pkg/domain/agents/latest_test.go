package agents

import (
	"slices"
	"testing"
)

func TestLatestModel(t *testing.T) {
	all := []string{"claude-opus-5-5", "claude-opus-5-10", "claude-opus-5-9", "claude-opus-4-20250514", "claude-sonnet-5", "claude-sonnet-4-9",
		"claude-haiku-5-5-20261001", "claude-haiku-5-5", "claude-3-5-sonnet-20241022", "claude-opus-9-9-preview", "anthropic/claude-opus-9-9"}
	for family, want := range map[string]string{"opus": "claude-opus-5-10", "sonnet": "claude-sonnet-5", "haiku": "claude-haiku-5-5", "fable": ""} {
		if got := LatestModel(family, all); got != want {
			t.Errorf("latest %s = %q, want %q", family, got, want)
		}
	}
	if got := LatestModel("opus", []string{"claude-opus-4-1", "claude-opus-4-20250514"}); got != "claude-opus-4-1" {
		t.Errorf("a date is not a minor version: %q", got)
	}
	if got := Families(all); !slices.Equal(got, []string{"haiku", "opus", "sonnet"}) {
		t.Errorf("families %v", got)
	}
}

func TestParseChoice(t *testing.T) {
	if m, f := ParseChoice(" latest:opus "); m != "" || f != "opus" {
		t.Errorf("choice: %q %q", m, f)
	}
	if m, f := ParseChoice("latest:"); m != "latest:" || f != "" {
		t.Errorf("not a choice: %q %q", m, f)
	}
}

func TestNewestListsOneModelPerFamilyAndTheHeldOne(t *testing.T) {
	all := []string{"claude-opus-5-10", "claude-opus-5-5", "claude-opus-4-1", "claude-sonnet-5-5", "claude-sonnet-4-9", "claude-3-5-sonnet-20241022", "gpt-4", "gpt-5"}
	for set, want := range map[string][]Listed{
		"":                {{ID: "claude-opus-5-10"}, {ID: "claude-sonnet-5-5"}, {ID: "claude-3-5-sonnet-20241022"}, {ID: "gpt-4"}, {ID: "gpt-5"}},
		"claude-opus-4-1": {{ID: "claude-opus-5-10"}, {ID: "claude-opus-4-1", Older: true}, {ID: "claude-sonnet-5-5"}, {ID: "claude-3-5-sonnet-20241022"}, {ID: "gpt-4"}, {ID: "gpt-5"}},
	} {
		if got := Newest(all, set); !slices.Equal(got, want) {
			t.Errorf("set %q: %+v, want %+v", set, got, want)
		}
	}
}
