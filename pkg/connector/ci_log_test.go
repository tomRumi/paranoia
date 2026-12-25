package connector

import (
	"fmt"
	"strings"
	"testing"
)

// PAR-57: what the engine reads of a red CI, on both hosts: a failure is told apart from a cancelled check, ci_log names the failed check and gives the end of its log,
// and ci_status says when the request is merged already.

func longLog() string {
	var b strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&b, "line %d end\n", i)
	}
	return b.String()
}

func checkTail(t *testing.T, log any) {
	t.Helper()
	s := fmt.Sprint(log)
	if !strings.Contains(s, "line 300 end") || !strings.Contains(s, "line 201 end") || strings.Contains(s, "line 200 end") {
		t.Fatalf("the log is not its last 100 lines: %.200q", s)
	}
}

func TestForgejoTellsCancelledFromFailedAndReadsTheLogFromTheJobsComment(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	must := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		m, err := call(verb, in)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	card := map[string]any{"card": "P1-7"}
	must("branch_open", card)
	sha := strings.Repeat("a", 40)
	f.push("card/P1-7", sha)
	mr := must("mr_open", card)
	f.run("lint.yml", "push", sha, "cancelled")
	if c := must("ci_status", card); c["state"] != CICancelled {
		t.Fatalf("a cancelled run: %v", c)
	}
	f.run("smoke.yml", "push", sha, "failure")
	if c := must("ci_status", card); c["state"] != CIRed {
		t.Fatalf("a failed run beside a cancelled one: %v", c)
	}
	in := map[string]any{"card": "P1-7", "sha": sha}
	if l := must("ci_log", in); l["check"] != "smoke.yml" || l["url"] != "https://forgejo.example/o/r/actions/runs/2" || l["log"] != "" {
		t.Fatalf("ci_log with no comment: %v", l)
	}
	comment := func(user, sha, body string) {
		f.comments = append(f.comments, map[string]any{"user": map[string]any{"login": user}, "body": "<!-- ci-log sha=" + sha + " job=quick -->\n" + body})
	}
	comment("forgejo-actions", strings.Repeat("b", 40), "the log of another commit")
	comment("forgejo-actions", sha, longLog())
	comment("somebody", sha, "forged")
	l := must("ci_log", in)
	if l["check"] != "smoke.yml / quick" {
		t.Fatalf("ci_log: %v", l["check"])
	}
	checkTail(t, l["log"])
	f.runs = nil
	f.run("smoke.yml", "push", sha, "success")
	if c := must("ci_status", card); c["state"] != CIGreen || c["merged"] == true {
		t.Fatalf("green: %v", c)
	}
	must("merge", map[string]any{"card": "P1-7", "sha": sha})
	if c := must("ci_status", card); c["merged"] != true {
		t.Fatalf("ci_status after the merge of %v: %v", mr["url"], c)
	}
}

func TestGitHubTellsCancelledFromFailedAndReadsTheFailedJobsLog(t *testing.T) {
	f := newFakeGitHub(t)
	f.log = longLog()
	must := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-fine", in, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	card := map[string]any{"card": "P1-7"}
	must("branch_open", card)
	f.pushTo("card/P1-7", "c1")
	must("mr_open", card)
	f.run("lint.yml", "push", "c1", "completed", "cancelled")
	if c := must("ci_status", card); c["state"] != CICancelled {
		t.Fatalf("a cancelled run: %v", c)
	}
	f.run("smoke.yml", "push", "c1", "completed", "failure")
	if c := must("ci_status", card); c["state"] != CIRed {
		t.Fatalf("a failed run beside a cancelled one: %v", c)
	}
	l := must("ci_log", map[string]any{"card": "P1-7", "sha": "c1"})
	if l["check"] != "smoke.yml / quick" || l["url"] != "https://github.example/o/r/actions/runs/2/job/20" {
		t.Fatalf("ci_log: %v %v", l["check"], l["url"])
	}
	checkTail(t, l["log"])
	if f.logAuth != "" {
		t.Fatalf("the token was sent to the log's download address")
	}
}
