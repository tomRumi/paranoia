package connector

import (
	"fmt"
	"strings"
	"testing"
)

// fakeCheck is one commit status on a commit as Forgejo's combined status lists it. An Actions runner's status has no creator and links the run; one an account posted has a creator.
type fakeCheck struct {
	context, state string
	run            int    // the Actions run the status links (the run number in its address)
	creator        string // "": the Actions runner; else the account that posted it
	description    string
}

// check records the status the runner posts for a run of the workflow: the run's own state is the status.
func (f *fakeForgejo) check(sha, context, workflow, event, state string) {
	f.run(workflow, event, sha, map[string]string{"success": "success", "failure": "failure", "pending": "running"}[state])
	f.post(sha, fakeCheck{context: context, state: state, run: len(f.runs)})
}

func (f *fakeForgejo) post(sha string, c fakeCheck) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checks == nil {
		f.checks = map[string][]fakeCheck{}
	}
	f.checks[sha] = append(f.checks[sha], c)
}

func (f *fakeForgejo) combinedStatus(sha string) map[string]any {
	out := []any{}
	for _, c := range f.checks[sha] {
		m := map[string]any{"context": c.context, "status": c.state, "creator": nil, "target_url": "", "description": c.description}
		if c.run > 0 {
			m["target_url"] = fmt.Sprintf("/o/r/actions/runs/%d/jobs/0", c.run)
		}
		if c.creator != "" {
			m["creator"] = map[string]any{"login": c.creator}
		}
		out = append(out, m)
	}
	return map[string]any{"sha": sha, "statuses": out, "total_count": len(out)}
}

// The production protection: smoke on push, gates on pull_request. The project's connector config names no workflow: the base branch's protection says what is required.
func protectedFixture(t *testing.T) (*fakeForgejo, func(string, map[string]any) (map[string]any, error)) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	f.protect = []string{"smoke / vet-build (push)", "gates / all (pull_request)"}
	return f, call
}

func openCard(f *fakeForgejo, call func(string, map[string]any) (map[string]any, error), card, sha string) map[string]any {
	call("branch_open", map[string]any{"card": card})
	f.push("card/"+card, sha)
	call("mr_open", map[string]any{"card": card})
	return map[string]any{"card": card, "sha": sha}
}

// PR #83: the smoke workflow was green and the required gates check red, and the config named smoke.yml only: the merge verb called it green. Protection says both are required.
func TestARedRequiredCheckFailsTheHeadWhateverElseIsGreen(t *testing.T) {
	f, call := protectedFixture(t)
	card := openCard(f, call, "R-1", "r1")
	f.check("r1", "smoke / vet-build (push)", "smoke.yml", "push", "success")
	f.check("r1", "gates / all (pull_request)", "gates.yml", "pull_request", "failure")
	c, err := call("ci_status", card)
	if err != nil || c["state"] != CIRed || !strings.Contains(fmt.Sprint(c["detail"]), "gates / all (pull_request) is failure") {
		t.Fatalf("a head with green smoke and red gates: %v %v", c, err)
	}
	if m, err := call("merge", card); err != nil || m["result"] != CINotGreen || len(f.merges) != 0 {
		t.Fatalf("merge of a head with a red required check: %v %v", m, err)
	}
}

// The base branch's head gets push runs only: gates (pull_request) never runs there, so it must not keep the head pending for ever.
func TestTheBaseHeadWaitsForPushChecksOnly(t *testing.T) {
	f, _ := protectedFixture(t)
	r, _ := f.runner(t)
	f.branches["main"] = "m5"
	f.check("m5", "smoke / vet-build (push)", "smoke.yml", "push", "success")
	got, err := ReadCIRuns(t.Context(), runnerCaller{r, f}, "p1", false)
	if err != nil || got.Base.State != CIGreen || len(got.Base.Runs) != 1 || got.Base.Runs[0].Workflow != "smoke / vet-build (push)" {
		t.Fatalf("base head with green smoke and no gates run: %+v %v", got.Base, err)
	}
}

// A required check that has not started is pending, not absent: the head is not green on the checks that did start.
func TestARequiredCheckNotStartedIsPending(t *testing.T) {
	f, call := protectedFixture(t)
	card := openCard(f, call, "R-2", "r2")
	f.check("r2", "smoke / vet-build (push)", "smoke.yml", "push", "success")
	c, err := call("ci_status", card)
	if err != nil || c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "gates / all (pull_request) has not run yet") {
		t.Fatalf("a head whose gates check has not started: %v %v", c, err)
	}
	f.check("r2", "gates / all (pull_request)", "gates.yml", "pull_request", "pending")
	if c, err := call("ci_status", card); err != nil || c["state"] != CIPending {
		t.Fatalf("a head whose gates check is running: %v %v", c, err)
	}
	f.checks["r2"][1].state = "success"
	if c, err := call("ci_status", card); err != nil || c["state"] != CIGreen {
		t.Fatalf("a head with every required check green: %v %v", c, err)
	}
}

// R20 b stays: a status an account posted (it has a creator, and no run of this commit behind it) is no proof that CI ran.
func TestAPostedStatusIsNotACheck(t *testing.T) {
	f, call := protectedFixture(t)
	card := openCard(f, call, "R-3", "r3")
	f.check("r3", "smoke / vet-build (push)", "smoke.yml", "push", "success")
	f.post("r3", fakeCheck{context: "gates / all (pull_request)", state: "success", creator: "ao-bot"})
	c, err := call("ci_status", card)
	if err != nil || c["state"] != CIPending || !strings.Contains(fmt.Sprint(c["detail"]), "not from a CI run of this commit") {
		t.Fatalf("a head whose gates status was posted by an account: %v %v", c, err)
	}
	f.checks["r3"][1] = fakeCheck{context: "gates / all (pull_request)", state: "success", run: 99} // links a run that is not this commit's
	if c, err := call("ci_status", card); err != nil || c["state"] != CIPending {
		t.Fatalf("a head whose gates status links no run of it: %v %v", c, err)
	}
	// posted by an account AND linking a real run of this very commit (smoke's): the creator alone says it is not the runner's
	f.checks["r3"][1] = fakeCheck{context: "gates / all (pull_request)", state: "success", run: 1, creator: "ao-bot"}
	if c, err := call("ci_status", card); err != nil || c["state"] != CIPending {
		t.Fatalf("a head whose gates status was posted by an account with a real run's link: %v %v", c, err)
	}
}

// Forgejo matches a protection's contexts as globs (services/pull/commit_status.go): "smoke / * (push)" is met by the status of any job of smoke, and a red one fails it.
func TestAProtectedContextIsAGlob(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	f.protect = []string{"smoke / * (push)"}
	card := openCard(f, call, "R-5", "r5")
	f.check("r5", "smoke / vet-build (push)", "smoke.yml", "push", "success")
	if c, err := call("ci_status", card); err != nil || c["state"] != CIGreen {
		t.Fatalf("a glob context met by a green job: %v %v", c, err)
	}
	f.check("r5", "smoke / lint (push)", "smoke.yml", "push", "failure")
	if c, err := call("ci_status", card); err != nil || c["state"] != CIRed {
		t.Fatalf("a glob context with a red job: %v %v", c, err)
	}
}

// Without protection the old behaviour: whatever ran, else none. A stored required_workflows in the project's config is ignored.
func TestNoProtectionKeepsWhateverRan(t *testing.T) {
	f := newFakeForgejo(t)
	_, call := f.runner(t)
	card := openCard(f, call, "R-4", "r4")
	f.run("smoke.yml", "push", "r4", "success")
	f.run("ui.yml", "push", "r4", "failure")
	if c, err := call("ci_status", card); err != nil || c["state"] != CIRed {
		t.Fatalf("an unprotected base with a red workflow that ran: %v %v", c, err)
	}
	f.runs[1].state = "success"
	if c, err := call("ci_status", card); err != nil || c["state"] != CIGreen || len(c["runs"].([]any)) != 2 {
		t.Fatalf("an unprotected base with both workflows green: %v %v", c, err)
	}
	if f.called("/status") {
		t.Errorf("the connector read a commit status of an unprotected repository: %v", f.calls)
	}
}
