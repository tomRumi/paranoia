package connector

import (
	"encoding/json"
	"fmt"
	"slices"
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

// PAR-207: every failed job is named with its own log, and a log that cannot be read says why.

func jobsOf(t *testing.T, l map[string]any) []CIJob {
	t.Helper()
	b, _ := json.Marshal(l)
	if err := Validate("ci_log", b); err != nil {
		t.Fatal(err)
	}
	var got CILog
	json.Unmarshal(b, &got)
	if len(got.Jobs) == 0 || got.Check != got.Jobs[0].Name || got.URL != got.Jobs[0].URL || got.Log != got.Jobs[0].Log { // an older broker reads check, url and log alone
		t.Fatalf("check, url and log are not the first job's: %+v", got)
	}
	return got.Jobs
}

func TestForgejoGivesEveryFailedJobItsOwnLog(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := openCard(f, call, "P1-8", "c8")
	for _, job := range []string{"quick", "test (1.22, linux/amd64)", "silent"} {
		f.check("c8", "smoke.yml / "+job+" (push)", "smoke.yml", "push", "failure")
	}
	f.check("c8", "smoke.yml / quick (pull_request)", "smoke.yml", "pull_request", "failure") // the same job under a second event
	f.check("c8", "smoke.yml / stopped (push)", "smoke.yml", "push", "failure")
	f.checks["c8"][4].description = "Has been cancelled"
	card["sha"] = "c8"
	l, err := call("ci_log", card)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, j := range jobsOf(t, l) {
		names = append(names, j.Name)
		if j.Log != "" || j.Unread != "" || !strings.Contains(j.URL, "/actions/runs/") || !strings.HasSuffix(j.URL, "/jobs/0") {
			t.Fatalf("a job that posted no log: %+v", j)
		}
	}
	if want := []string{"smoke.yml / quick", "smoke.yml / test (1.22, linux/amd64)", "smoke.yml / silent"}; !slices.Equal(names, want) {
		t.Fatalf("jobs %q, want %q", names, want)
	}
}

func TestForgejoReadsOnlyTheActionsUsersLogOfEachJob(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	sha := strings.Repeat("c", 40)
	in := openCard(f, call, "P1-9", sha)
	for _, job := range []string{"quick", "test (1.22, linux/amd64)", "other"} {
		f.check(sha, "smoke.yml / "+job+" (push)", "smoke.yml", "push", "failure")
	}
	comment := func(user, job, body string) {
		f.comments = append(f.comments, map[string]any{"user": map[string]any{"login": user}, "body": "<!-- ci-log sha=" + sha + " job=" + job + " -->\n" + body})
	}
	comment("forgejo-actions", "quick", longLog())
	comment("forgejo-actions", "test (1.22, linux/amd64)", "matrix broke\n")
	comment("somebody", "quick", "forged")
	comment("somebody", "other", "forged")
	l, err := call("ci_log", in)
	if err != nil {
		t.Fatal(err)
	}
	jobs := jobsOf(t, l)
	checkTail(t, jobs[0].Log)
	if len(jobs) != 3 || jobs[1].Log != "matrix broke" || jobs[2].Log != "" || strings.Contains(fmt.Sprint(jobs), "forged") {
		t.Fatalf("jobs: %.600v", jobs)
	}
	f.commentsDenied = true
	if l, err = call("ci_log", in); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobsOf(t, l) {
		if !strings.Contains(j.Unread, "HTTP 403") || !strings.Contains(j.Unread, "The bot token lacks read:issue: set a new one under Integrations, Code hosts") {
			t.Fatalf("unread: %+v", j)
		}
	}
}

func TestGitHubGivesEveryFailedJobsLogAndSaysWhyOneCannotBeRead(t *testing.T) {
	f := newFakeGitHub(t)
	f.log = longLog()
	call := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		m, err := f.call(t, verb, "tok-fine", in, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
	card := map[string]any{"card": "P1-8"}
	call("branch_open", card)
	f.pushTo("card/P1-8", "c1")
	call("mr_open", card)
	f.run("lint.yml", "push", "c1", "completed", "failure")
	f.run("smoke.yml", "push", "c1", "completed", "failure")
	f.run("boot.yml", "push", "c1", "completed", "startup_failure")
	f.noJobs = 3
	in := map[string]any{"card": "P1-8", "sha": "c1"}
	jobs := jobsOf(t, call("ci_log", in))
	if len(jobs) != 3 || jobs[0].Name != "lint.yml / quick" || jobs[1].Name != "smoke.yml / quick" || jobs[2].Name != "boot.yml" || jobs[2].Note == "" {
		t.Fatalf("jobs: %.600v", jobs)
	}
	checkTail(t, jobs[0].Log)
	checkTail(t, jobs[1].Log)
	f.logGone = true
	jobs = jobsOf(t, call("ci_log", in))
	if j := jobs[0]; j.Log != "" || !strings.Contains(j.Unread, "answered HTTP 403") || strings.Contains(j.Unread, "://") {
		t.Fatalf("unread: %+v", j)
	}
}

func TestGitHubNamesEveryJobWhenTheLogsAreSlow(t *testing.T) {
	for _, c := range []struct {
		slow       string
		jobs, read int
	}{{"hang", 6, 0}, {"drip", 3, 2}} {
		t.Run(c.slow, func(t *testing.T) {
			f := newFakeGitHub(t)
			f.log, f.logSlow = longLog(), c.slow
			cfg := f.cfg()
			cfg["timeout_seconds"] = 12
			call := func(verb string, in map[string]any) map[string]any {
				t.Helper()
				m, err := f.call(t, verb, "tok-fine", in, cfg)
				if err != nil {
					t.Fatalf("%s: %v", verb, err)
				}
				return m
			}
			card := map[string]any{"card": "P1-8"}
			call("branch_open", card)
			f.pushTo("card/P1-8", "c1")
			call("mr_open", card)
			for i := range c.jobs {
				f.run(fmt.Sprintf("w%d.yml", i), "push", "c1", "completed", "failure")
			}
			jobs := jobsOf(t, call("ci_log", map[string]any{"card": "P1-8", "sha": "c1"}))
			read := 0
			for _, j := range jobs {
				if j.Log != "" {
					read++
				} else if j.Unread == "" {
					t.Errorf("no log and no reason: %+v", j)
				}
			}
			if len(jobs) != c.jobs || read != c.read {
				t.Fatalf("%d jobs, %d logs read: %.900v", len(jobs), read, jobs)
			}
		})
	}
}

// A workflow's name and a job's name may hold " / " themselves: the posted name is matched at the end of the check's.
func TestForgejoFindsTheLogWhenNamesHoldASlash(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	sha := strings.Repeat("a", 40)
	card := openCard(f, call, "P1-11", sha)
	for _, name := range []string{"CI / CD / test", "CI / CD / lint / web", "CI / CD / silent"} {
		f.check(sha, name+" (push)", "ci.yml", "push", "failure")
	}
	for i, job := range []string{"test", "web", "lint / web"} { // "web" is a shorter end of "lint / web"'s check too
		f.comments = append(f.comments, map[string]any{"user": map[string]any{"login": "forgejo-actions"}, "body": fmt.Sprintf("<!-- ci-log sha=%s job=%s -->\nlog %d\n", sha, job, i)})
	}
	card["sha"] = sha
	l, err := call("ci_log", card)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range jobsOf(t, l) {
		got = append(got, j.Name+": "+strings.TrimSpace(j.Log))
	}
	if want := []string{"CI / CD / test: log 0", "CI / CD / lint / web: log 2", "CI / CD / silent: "}; !slices.Equal(got, want) {
		t.Fatalf("jobs %q, want %q", got, want)
	}
}
