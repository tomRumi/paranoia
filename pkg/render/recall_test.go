package render

import (
	"strings"
	"testing"
)

// What the starting brief says about the recall (D17), by the status the launcher recorded. No database.
func TestRecallTextSaysWhatHappenedAtTheStart(t *testing.T) {
	if got := recallText("", "", false); got != "" {
		t.Errorf("a run that was not asked: %q", got)
	}
	if got := recallText("ok", "[memory-context]\nHIT\n[/memory-context]\n", false); !strings.Contains(got, "HIT") || !strings.Contains(got, "check it before you rely on it") {
		t.Errorf("hits: %q", got)
	}
	if got := recallText("empty", "", false); !strings.Contains(got, "nothing found") {
		t.Errorf("empty: %q", got)
	}
	if got := recallText("unavailable", "Memory server x did not answer", false); !strings.Contains(got, "unavailable at the start") || !strings.Contains(got, "did not answer") {
		t.Errorf("unavailable: %q", got)
	}
	if strings.Contains(recallText("ok", "x", false)+recallText("empty", "", false)+recallText("unavailable", "x", false), "<") {
		t.Error("an angle-bracket tag in the brief")
	}
}
