package connector

import (
	"fmt"
	"strings"
	"testing"
)

// fakeJob is one check run of GitHub Actions: a job of a workflow run (its check suite). app is who posted it.
type fakeJob struct {
	sha, name, app string
	run            int
}

func (f *fakeGitHub) job(sha, name, workflow, event, state string) {
	st, concl, _ := strings.Cut(state, "/")
	f.run(workflow, event, sha, st, concl)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, fakeJob{sha: sha, name: name, app: "github-actions", run: len(f.runs)})
}

func (f *fakeGitHub) checkRuns(sha string) map[string]any {
	out := []any{}
	for _, j := range f.jobs {
		if j.sha != sha {
			continue
		}
		st, concl, _ := strings.Cut(f.runs[j.run-1].state, "/")
		out = append(out, map[string]any{"name": j.name, "status": st, "conclusion": concl, "app": map[string]any{"slug": j.app}, "check_suite": map[string]any{"id": j.run},
			"html_url": fmt.Sprintf("https://github.example/o/r/runs/%d", j.run)})
	}
	return map[string]any{"total_count": len(out), "check_runs": out}
}

func githubProtected(t *testing.T) (*fakeGitHub, func(string, map[string]any) map[string]any) {
	f := newFakeGitHub(t)
	f.protect = []string{"vet-build", "all"}
	return f, func(verb string, in map[string]any) map[string]any {
		if in == nil {
			in = map[string]any{"card": "P1-1"}
		}
		m, err := f.call(t, verb, "tok-classic", in, f.cfg())
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		return m
	}
}

// Same rules as the Forgejo connector, as GitHub names them: the required contexts are check runs of GitHub Actions, their event is that of the run of the same suite.
func TestGitHubReadsTheRequiredChecksOfTheProtection(t *testing.T) {
	f, call := githubProtected(t)
	call("branch_open", nil)
	f.pushTo("card/P1-1", "g1")
	call("mr_open", nil)
	f.job("g1", "vet-build", "smoke.yml", "push", "completed/success")
	f.job("g1", "all", "gates.yml", "pull_request", "completed/failure")
	if c := call("ci_status", nil); c["state"] != CIRed {
		t.Fatalf("green smoke, red gates: %v", c)
	}
	f.runs[1].state = "in_progress/"
	if c := call("ci_status", nil); c["state"] != CIPending {
		t.Fatalf("gates running: %v", c)
	}
	f.jobs = f.jobs[:1] // the gates job has not started
	if c := call("ci_status", nil); c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "all has not run yet") {
		t.Fatalf("gates not started: %v", c)
	}
	f.jobs = append(f.jobs, fakeJob{sha: "g1", name: "all", app: "other-app", run: 2}) // another app's check run is no proof
	if c := call("ci_status", nil); c["state"] != CIPending {
		t.Fatalf("a check run of another app: %v", c)
	}
	// the base head: only what ran on push counts
	f.branches["main"] = "m7"
	f.job("m7", "vet-build", "smoke.yml", "push", "completed/success")
	if got := call("ci_runs", map[string]any{"prs": false}); got["base"].(map[string]any)["state"] != CIGreen {
		t.Fatalf("the base head with green smoke: %v", got["base"])
	}
}

// A check run another app posted under a required name is no proof (R20 b): its run is green, the Actions job of that name is missing, so the head waits.
func TestGitHubIgnoresACheckRunOfAnotherApp(t *testing.T) {
	f, call := githubProtected(t)
	call("branch_open", nil)
	f.pushTo("card/P1-1", "g2")
	call("mr_open", nil)
	f.job("g2", "vet-build", "smoke.yml", "push", "completed/success")
	f.job("g2", "all", "gates.yml", "pull_request", "completed/success")
	f.jobs[1].app = "forger"
	if c := call("ci_status", nil); c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "all has not run yet") {
		t.Fatalf("a green check run of another app under a required name: %v", c)
	}
	f.jobs[1].app = "github-actions"
	if c := call("ci_status", nil); c["state"] != CIGreen {
		t.Fatalf("the same run from Actions: %v", c)
	}
}

// A base branch whose required checks run only on pull_request has nothing to wait for on its own head, as on Forgejo.
func TestGitHubBaseWithOnlyPullRequestChecksIsNotWaitedFor(t *testing.T) {
	f, call := githubProtected(t)
	f.branches["main"] = "m8"
	f.job("m8", "all", "gates.yml", "pull_request", "completed/success")
	if got := call("ci_runs", map[string]any{"prs": false}); got["base"].(map[string]any)["state"] != CINone {
		t.Fatalf("the base head with only pull_request checks: %v", got["base"])
	}
}
