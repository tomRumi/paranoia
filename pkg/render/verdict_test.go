package render

import (
	"strings"
	"testing"
)

// The starting brief names the exact verdict words the graph routes on after this step, so the agent need not guess them and the broker's refusal (pkg/broker/result.go) is never a surprise.
func TestTheBriefListsTheVerdictWordsOfTheStep(t *testing.T) {
	got := verdictText([]string{"pass", "fail"}, false)
	for _, want := range []string{"pass, fail", "any other word is refused", "could_not_finish"} {
		if !strings.Contains(got, want) {
			t.Errorf("the brief lacks %q: %q", want, got)
		}
	}
	if verdictText(nil, false) != "" {
		t.Error("a step that no verdict condition follows has no list: the role's own words apply")
	}
}
