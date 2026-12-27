package gate

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"testing"

	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-207: every failed job reaches the engineer with the end of its log, and a log that cannot be read is tried again before the engineer goes on without it.

const failureEvidence = `SELECT coalesce(max(body),'') FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title LIKE 'CI failure for %'`

func job(name, log string) map[string]any {
	return map[string]any{"name": name, "url": "http://fake/job/" + name, "log": log}
}

func longLog(name string) string {
	var b strings.Builder
	for i := 1; i <= 500; i++ {
		fmt.Fprintf(&b, "%s line %d of the log, %s\n", name, i, strings.Repeat("x", 100))
	}
	return b.String()
}

// logParts is what the evidence quotes of the logs, all jobs together.
func logParts(body string) (lines, size int) {
	for _, part := range strings.Split(body, "The end of this job's log:\n")[1:] {
		part, _, _ = strings.Cut(part, "\nFailing check: ")
		part = strings.TrimRight(part, "\n")
		lines, size = lines+strings.Count(part, "\n")+1, size+len(part)
	}
	return lines, size
}

func TestEveryFailedJobReachesTheEngineerWithinOneBudget(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	unposted := job("lint", "")
	noted := job("e2e", "")
	noted["note"] = "Ten logs were read: open the link."
	host.CI, host.Jobs = "failure", []map[string]any{job("alpha", longLog("alpha")), unposted, job("beta", longLog("beta")), noted}
	implement(t, w, id)
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("a job without a log must not be waited for: %+v", v)
	}
	body := w.Str(failureEvidence, id)
	for _, want := range []string{"Failing check: alpha\nLink: http://fake/job/alpha\n", "alpha line 500 ", "Failing check: beta\nLink: http://fake/job/beta\n", "beta line 500 ",
		"Failing check: lint\nLink: http://fake/job/lint\nThis job posts no log.", "Failing check: e2e\nLink: http://fake/job/e2e\nTen logs were read"} {
		if !strings.Contains(body, want) {
			t.Errorf("the evidence does not hold %q:\n%s", want, body)
		}
	}
	if lines, size := logParts(body); lines > 100 || size > 8000 {
		t.Fatalf("the logs take %d lines and %d bytes", lines, size)
	}
}

func TestJobsBeyondTheBudgetAreStillNamed(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	host.CI = "failure"
	for i := range 130 {
		host.Jobs = append(host.Jobs, job(fmt.Sprintf("job%d", i), fmt.Sprintf("output of job %d", i)))
	}
	implement(t, w, id)
	body := w.Str(failureEvidence, id)
	for i := range 130 {
		if !strings.Contains(body, fmt.Sprintf("Failing check: job%d\nLink: http://fake/job/job%d\n", i, i)) {
			t.Fatalf("job%d is not named with its link", i)
		}
	}
	if lines, size := logParts(body); lines != 100 || size > 8000 {
		t.Fatalf("the logs take %d lines and %d bytes", lines, size)
	}
	if n := strings.Count(body, "does not fit beside the others"); n != 30 {
		t.Fatalf("%d jobs said not to fit, want 30", n)
	}
}

// redAt brings a card to a red CI at the step after Implement or at Publish, and says which node's round a send-back there costs.
func redAt(t *testing.T, publish bool, set func(*fakes.CodeHost)) (*World, *fakes.CodeHost, int64, string) {
	t.Helper()
	w, host, id := ciWorld(t, Options{})
	node := "n22"
	if publish {
		node = "n16"
		w.WalkTo(id, "n15", "waiting_gate")
		set(host)
		if err := w.ApproveGate(id); err != nil {
			t.Fatal(err)
		}
		w.Drain()
		return w, host, id, node
	}
	set(host)
	implement(t, w, id)
	return w, host, id, node
}

func TestALogThatCannotBeReadOnceCostsNoRound(t *testing.T) {
	dbtest.Parallel(t)
	for _, publish := range []bool{false, true} {
		t.Run(fmt.Sprintf("publish %v", publish), func(t *testing.T) {
			w, _, id, node := redAt(t, publish, func(h *fakes.CodeHost) {
				h.CI, h.Log, h.LogFails, h.LogError = "failure", "the last line", 1, "the code host is busy"
			})
			runs := w.runsOf(id, "n8")
			if v := w.View(id); v.State != "ready" || !strings.Contains(v.Detail, "reading its log again") || w.Str(failureEvidence, id) != "" || w.asked(id) != 0 {
				t.Fatalf("after the first failure to read: %+v", v)
			}
			look(w, id)
			v := w.View(id)
			if v.Node != "n8" || v.State != "running" || !strings.Contains(v.Rounds, `"`+node+`": 1`) || w.runsOf(id, "n8") != runs+1 {
				t.Fatalf("after the second look: %+v", v)
			}
			if body := w.Str(failureEvidence, id); !strings.Contains(body, "the last line") || strings.Contains(body, "busy") {
				t.Fatalf("the engineer was not given the log:\n%s", body)
			}
		})
	}
}

// Runs alone: it swaps the process's log output, which every test beside it would write into.
func TestALogThatStaysUnreadableIsGivenUpAfterTwoMinutes(t *testing.T) {
	why := "HTTP 403: " + strings.Repeat("a long reason from the code host, ", 40) + "THE LAST WORDS"
	for _, c := range []struct{ publish, restart bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("publish %v restart %v", c.publish, c.restart), func(t *testing.T) {
			var said bytes.Buffer
			old := log.Writer()
			log.SetOutput(&said)
			defer log.SetOutput(old)
			w, _, id, node := redAt(t, c.publish, func(h *fakes.CodeHost) { h.CI, h.LogFails, h.LogError = "failure", 1000, why })
			age := func(by string) {
				w.X(`UPDATE ao.effects SET output=jsonb_set(output,'{unread_since}',to_jsonb(now()-$2::interval)) WHERE card_id=$1 AND output ? 'unread_since'`, id, by)
			}
			age("90 seconds")
			if c.restart {
				w.Restart()
			}
			look(w, id)
			if v := w.View(id); v.State != "ready" || w.Str(failureEvidence, id) != "" {
				t.Fatalf("given up before two minutes: %+v", v)
			}
			age("121 seconds")
			look(w, id)
			if v := w.View(id); v.Node != "n8" || v.State != "running" || !strings.Contains(v.Rounds, `"`+node+`": 1`) {
				t.Fatalf("after two minutes: %+v", v)
			}
			body := w.Str(failureEvidence, id)
			for _, want := range []string{"Failing check: ci.yml\n", "Link: http://fake/runs/" + cardKeyOf(w, id), "Its log could not be read: ", "THE LAST WORDS"} {
				if !strings.Contains(body, want) {
					t.Errorf("the evidence does not hold %q:\n%s", want, body)
				}
			}
			if !strings.Contains(said.String(), "THE LAST WORDS") {
				t.Errorf("the app's log does not hold the whole reason:\n%s", said.String())
			}
		})
	}
}
