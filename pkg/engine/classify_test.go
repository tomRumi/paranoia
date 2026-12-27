package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store/dbtest"
)

// The exit table (design 4.5) and the look at a running container, walked with no database: what one look decides, and nothing else.
func TestClassifyIsTheExitTable(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	live := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	justNow := now.Add(-time.Second)
	fresh := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &justNow}
	pass := []byte(`{"verdict":"pass","summary":"s"}`)
	exited := func(code int) contract.ContainerState {
		return contract.ContainerState{Exists: true, Status: "exited", ExitCode: code}
	}
	oom := contract.ContainerState{Exists: true, Status: "exited", ExitCode: 137, OOMKilled: true}
	cases := []struct {
		name   string
		run    *liveRun
		st     contract.ContainerState
		asked  error
		status string // how the run ends, "" = it goes on
		tag    string
		then   string
	}{
		{"podman does not answer", live, contract.ContainerState{}, errors.New("x"), "", "", thenAsk},
		{"vanished", live, contract.ContainerState{}, nil, "lost", "INFRA", thenBlock},
		{"still running", live, contract.ContainerState{Exists: true, Status: "running"}, nil, "", "", thenPoll},
		{"created and young", fresh, contract.ContainerState{Exists: true, Status: "created"}, nil, "", "", thenPoll},
		{"exit 0 with a verdict", live, contract.ContainerState{Exists: true, Status: "exited", Result: pass}, nil, "ok", "", thenAdvance},
		{"exit 0 with no result", live, exited(0), nil, "failed", "AGENT", thenNudge},
		{"exit 0, could not finish", live, contract.ContainerState{Exists: true, Status: "exited", Result: []byte(`{"verdict":"could_not_finish","cause":"agent","needs":"x"}`)}, nil, "failed", "AGENT", thenBlock},
		{"cap", live, exited(15), nil, "stopped", "AGENT", thenBlock},
		{"contract", live, exited(2), nil, "failed", "INFRA", thenBlock},
		{"session", live, exited(10), nil, "failed", "INFRA", thenBlock},
		{"auth", live, exited(11), nil, "failed", "INFRA", thenBlock},
		{"rate limit", live, exited(12), nil, "failed", "INFRA", thenWait},
		{"crash", live, exited(13), nil, "failed", "INFRA", thenRetry},
		{"killed from outside", live, exited(137), nil, "failed", "INFRA", thenRetry},
		{"stopped from outside", live, exited(143), nil, "failed", "INFRA", thenRetry},
		{"oom", live, oom, nil, "failed", "INFRA", thenBlock},
		{"unknown exit", live, exited(99), nil, "failed", "INFRA", thenBlock},
	}
	for _, c := range cases {
		o := classify(seen{run: c.run, st: c.st, asked: c.asked, now: now, grace: 20 * time.Second, node: "Build"})
		got := ""
		if o.end != nil {
			got = o.end.status
		}
		tag := ""
		if o.end != nil {
			tag = o.end.tag
		}
		if got != c.status || tag != c.tag || o.then != c.then {
			t.Errorf("%s: ends %q/%q then %q, want %q/%q then %q", c.name, got, tag, o.then, c.status, c.tag, c.then)
		}
	}
	old := now.Add(-time.Hour)
	never := &liveRun{Name: "ao-x", StartedAt: &old}
	if o := classify(seen{run: never, st: contract.ContainerState{Exists: true, Status: "created"}, now: now, grace: 20 * time.Second}); o.then != thenRetry || o.end.status != "failed" {
		t.Errorf("a container created and never started must end failed and be retried: %+v", o)
	}
}

// A question the run left open parks it, but only when the turn ended well: a crash or a cap with a question open is still a crash or a cap, and a question changes nothing about a run
// that is still going.
func TestAnOpenQuestionParksOnlyARunThatExitedZero(t *testing.T) {
	dbtest.Parallel(t)
	r := &liveRun{Name: "c", Provider: "p"}
	for _, c := range []struct {
		name   string
		st     contract.ContainerState
		status string
		then   string
	}{
		{"exit 0", contract.ContainerState{Exists: true, Status: "exited"}, "parked", thenPark},
		{"exit 0 even with a verdict in hand", contract.ContainerState{Exists: true, Status: "exited", Result: []byte(`{"verdict":"pass"}`)}, "parked", thenPark},
		{"cap", contract.ContainerState{Exists: true, Status: "exited", ExitCode: 15}, "stopped", thenBlock},
		{"crash", contract.ContainerState{Exists: true, Status: "exited", ExitCode: 13}, "failed", thenRetry},
		{"still running", contract.ContainerState{Exists: true, Status: "running"}, "", thenPoll},
	} {
		o := classify(seen{run: r, st: c.st, now: time.Now(), grace: time.Minute, node: "n", question: true})
		got := ""
		if o.end != nil {
			got = o.end.status
		}
		if got != c.status || o.then != c.then {
			t.Errorf("%s: ends %q then %q, want %q then %q", c.name, got, o.then, c.status, c.then)
		}
	}
}

// E7 (design 8.4): a run that stopped at a cap says which cap and what it last said, on the card; the owner reads the card, not the run page. Without a report the sentence is the generic one.
func TestAStoppedRunSaysWhichCapAndWhatItLastSaid(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	run := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	cases := []struct{ report, want string }{
		{`{"stop_reason":"turn_cap","turns":40,"summary":"Done: the parser. Not done: the tests."}`, "Stopped at the turn cap after 40 turns. Last statement: Done: the parser. Not done: the tests. Re-run continues it."},
		{`{"stop_reason":"context","summary":"x"}`, "Stopped at the context limit. Last statement: x. Re-run continues it."},
		{``, "The agent stopped at a cap and left a report. Re-run continues it."},
		{`not json`, "The agent stopped at a cap and left a report. Re-run continues it."},
		{`{"stop_reason":"end_turn","summary":"fine"}`, "The agent stopped at a cap and left a report. Re-run continues it."},
	}
	for _, c := range cases {
		st := contract.ContainerState{Exists: true, Status: "exited", ExitCode: 15, Report: []byte(c.report)}
		o := classify(seen{run: run, st: st, now: now, grace: 20 * time.Second, node: "Build"})
		if o.why != c.want {
			t.Errorf("report %q:\n got  %q\n want %q", c.report, o.why, c.want)
		}
	}
	for _, n := range []int{3000, 5000} { // a statement is kept up to cut.Max; beyond it the cut is said
		long := `{"stop_reason":"turn_cap","turns":3,"summary":"line one\nline two ` + strings.Repeat("x", n) + ` END"}`
		o := classify(seen{run: run, st: contract.ContainerState{Exists: true, Status: "exited", ExitCode: 15, Report: []byte(long)}, now: now, grace: 20 * time.Second, node: "Build"})
		whole, marked := strings.Contains(o.why, "x END."), strings.Contains(o.why, "(cut; the rest is not kept)")
		if whole != (n < cut.Max) || marked == whole || len(o.why) > cut.Max+200 || !strings.HasSuffix(o.why, "Re-run continues it.") {
			t.Errorf("statement of %d: whole %v, marked %v, %d long", n, whole, marked, len(o.why))
		}
	}
}

// A container that exited whose work could not be taken back is Blocked INFRA whatever its exit said (a pass, a question, a failure): the work belongs to the card and the next agent needs it.
func TestClassifyBlocksARunWhoseWorkWasNotTakenBack(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	live := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	pass := []byte(`{"verdict":"pass","summary":"s"}`)
	for name, st := range map[string]contract.ContainerState{
		"a pass":     {Exists: true, Status: "exited", Result: pass},
		"a failure":  {Exists: true, Status: "exited", ExitCode: 2},
		"a question": {Exists: true, Status: "exited"},
	} {
		o := classify(seen{run: live, st: st, now: now, node: "Build", question: name == "a question", tookBack: errors.New("cannot bundle")})
		if o.then != thenBlock || o.tag != "INFRA" || o.end == nil || o.end.status != "failed" || !strings.Contains(o.why, "taken back") || !strings.Contains(o.why, "cannot bundle") {
			t.Errorf("%s: %+v", name, o)
		}
	}
	o := classify(seen{run: live, st: contract.ContainerState{Exists: true, Status: "exited", Result: pass}, now: now, node: "Build", tookBack: context.DeadlineExceeded})
	if o.then != thenBlock || !strings.Contains(o.why, "in time") {
		t.Errorf("a take-back that ran out of time says so: %+v", o)
	}
}

// could_not_finish carries a cause and needs (the broker requires both): the cause is the Blocked tag, the tile says who waits for what, and the run itself ends failed INFRA or AGENT (runs have no OWNER tag).
func TestCouldNotFinishCauseIsTheTag(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	live := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	for _, c := range []struct{ cause, tag, runTag, why string }{
		{"infra", "AGENT", "AGENT", "The agent says the setup lacks something it needs: no browser. That is the agent's own report; the product has not judged it."},
		{"owner", "OWNER", "AGENT", "Waits for you: no browser"},
		{"agent", "AGENT", "AGENT", "The agent could not finish: no browser"},
	} {
		res := []byte(`{"verdict":"could_not_finish","summary":"s","cause":"` + c.cause + `","needs":"no browser"}`)
		o := classify(seen{run: live, st: contract.ContainerState{Exists: true, Status: "exited", Result: res}, now: now, grace: time.Minute, node: "n"})
		if o.then != thenBlock || o.tag != c.tag || o.end.tag != c.runTag || o.why != c.why {
			t.Errorf("cause %s: blocks %q (run %q) with %q, want %q (%q) with %q", c.cause, o.tag, o.end.tag, o.why, c.tag, c.runTag, c.why)
		}
	}
}

// A could_not_finish whose cause is infra and that names the programs the run's environment lacks is an environment problem the image fixes, for any program of any stack: the card blocks
// as INFRA with the words naming them, and the block records the Image page's recipe section as its fix. A report that names none, or whose cause is not infra, stays the agent's word.
func TestAMissingProgramInTheEnvironmentIsAnImageProblemWithItsFix(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	live := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	run := func(report string) outcome {
		return classify(seen{run: live, slug: "jr1", st: contract.ContainerState{Exists: true, Status: "exited", Result: []byte(report)}, now: now, grace: time.Minute, node: "n"})
	}
	o := run(`{"verdict":"could_not_finish","summary":"s","cause":"infra","needs":"pytest is not installed, no pip, offline","missing":["pytest"," cargo "]}`)
	if o.then != thenBlock || o.tag != "INFRA" || o.end.tag != "INFRA" {
		t.Fatalf("a missing program is a setup problem: %+v", o)
	}
	if o.fix == nil || o.fix.Href != "/projects/jr1/environment/image#image-advanced" || o.fix.Label != "Build the image from a recipe" {
		t.Errorf("the block's fix is the Image page's recipe section: %+v", o.fix)
	}
	if !strings.Contains(o.why, "pytest, cargo") || !strings.Contains(o.why, "pytest is not installed") {
		t.Errorf("the words name the programs and keep the agent's line: %q", o.why)
	}
	for name, report := range map[string]string{
		"infra, no program named": `{"verdict":"could_not_finish","summary":"s","cause":"infra","needs":"no browser"}`,
		"owner, programs named":   `{"verdict":"could_not_finish","summary":"s","cause":"owner","needs":"decide","missing":["pytest"]}`,
		"agent, programs named":   `{"verdict":"could_not_finish","summary":"s","cause":"agent","needs":"stuck","missing":["pytest"]}`,
		"infra, only blanks":      `{"verdict":"could_not_finish","summary":"s","cause":"infra","needs":"no browser","missing":[" ",""]}`,
	} {
		if o := run(report); o.fix != nil || o.tag == "INFRA" {
			t.Errorf("%s is not an image problem: %+v", name, o)
		}
	}
}

// Run e, 4.3: a harness that exits 13 after the broker refused its pass for a reason of the project's configuration is a configuration stop, not a crash: no retry, the refusal's own
// sentence, and the page that fixes it. Exit 13 with no such refusal stays the retried crash.
func TestExit13AfterAConfigurationRefusalIsAStopWithItsFixNotARetry(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	run := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	st := contract.ContainerState{Exists: true, Status: "exited", ExitCode: 13}
	p := &ready.Problem{Code: "evidence_kind", Class: ready.Configuration, Text: "The project declares no evidence kind. Choose one in its settings.", Fix: &ready.Fix{Href: "/projects/p/settings#evidence_kind", Label: "Open the settings"}}
	o := classify(seen{run: run, st: st, now: now, grace: time.Minute, node: "QA", refusal: p})
	if o.then != thenBlock || o.tag != "INFRA" || o.why != p.Text || o.end == nil || o.end.status != "failed" || o.end.reason != p.Text {
		t.Errorf("%+v", o)
	}
	if o := classify(seen{run: run, st: st, now: now, grace: time.Minute, node: "QA"}); o.then != thenRetry {
		t.Errorf("exit 13 with no refusal is still retried: %+v", o)
	}
	ok := contract.ContainerState{Exists: true, Status: "exited", ExitCode: 0, Result: []byte(`{"verdict":"bug","summary":"s"}`)}
	if o := classify(seen{run: run, st: ok, now: now, grace: time.Minute, node: "QA", refusal: p}); o.then != thenAdvance {
		t.Errorf("an agent that went on and reported honestly is not stopped by the refusal it met: %+v", o)
	}
}

// agentLeft is the error the git take-back gives when the agent left its work outside the card's branch (pkg/gitsync AgentWorkError): the agent's own doing.
type agentLeft struct{}

func (agentLeft) Error() string {
	return "the agent left work that is not on the card branch card/X-1 (commit it there): uncommitted changes in: README.md"
}
func (agentLeft) AgentFault() bool { return true }

// Real run 3 (problem 10): the engineer left README.md uncommitted and the card was Blocked INFRA "setup problem", though no setup is wrong and the owner can fix nothing. Work that the agent left
// outside the card's branch is the AGENT's; a take-back that failed for the box (a bundle, a timeout) stays INFRA.
func TestClassifyCallsWorkTheAgentLeftUncommittedTheAgentsAndNotTheSetups(t *testing.T) {
	dbtest.Parallel(t)
	now := time.Now()
	started := now.Add(-time.Minute)
	live := &liveRun{Name: "ao-x", Provider: "p", StartedAt: &started}
	st := contract.ContainerState{Exists: true, Status: "exited", Result: []byte(`{"verdict":"pass","summary":"s"}`)}
	o := classify(seen{run: live, st: st, now: now, node: "Implement", tookBack: fmt.Errorf("take-back: %w", agentLeft{})})
	if o.then != thenBlock || o.tag != "AGENT" || o.end == nil || o.end.tag != "AGENT" || o.end.status != "failed" || !strings.Contains(o.why, "uncommitted changes in: README.md") || !strings.Contains(o.why, "Re-run") {
		t.Errorf("work the agent left uncommitted: %+v / %+v", o, o.end)
	}
	if strings.Contains(o.why, "Fix the cause") {
		t.Errorf("the owner is not told to fix a cause there is none for: %q", o.why)
	}
	o = classify(seen{run: live, st: st, now: now, node: "Implement", tookBack: errors.New("cannot bundle")})
	if o.tag != "INFRA" {
		t.Errorf("a take-back the box failed stays INFRA: %+v", o)
	}
}
