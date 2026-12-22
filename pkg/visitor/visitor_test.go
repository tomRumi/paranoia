package visitor

import (
	"reflect"
	"testing"
)

// The record is the harness's tool lines. Both harnesses' shapes: claude writes "<tool> <args>" then "result ok|failed"; pi writes "<tool> <args>" then "<tool> ok|failed".
func TestTheCallsAreReadFromBothHarnessShapes(t *testing.T) {
	claude := []string{`Bash {"command":"ls"}`, "result ok", `mcp__playwright__browser_navigate {"url":"https://x.test/a"}`, "result failed"}
	got := SettledCalls(claude)
	if len(got) != 1 || got[0].Name != "Bash" {
		t.Errorf("claude shape: only the call that ended ok counts: %+v", got)
	}
	pi := []string{`shell {"cmd":"./check.sh"}`, "shell ok", `shell {"cmd":"false"}`}
	got = SettledCalls(pi)
	if len(got) != 1 || !reflect.DeepEqual(got[0].Args, `{"cmd":"./check.sh"}`) {
		t.Errorf("pi shape: %+v", got)
	}
}

func TestTwoSpellingsOfAPageAreOne(t *testing.T) {
	if _, a := normPage("https://X.test/a/"); a != "x.test/a" {
		t.Errorf("a trailing slash and case are one page: %q", a)
	}
	if !sameHost("https://x.test/p", "https://x.test/") || sameHost("https://other.test/", "https://x.test/") {
		t.Error("same host")
	}
}
