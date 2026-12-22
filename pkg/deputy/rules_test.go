package deputy_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/deputy"
)

// B1 fix2 item 2 (decision ORCH): a chat turn never records a pass (refused in words that point at start_check); it may record fail or cannot_check. A check run may record any.
func TestChatNeverRecordsAPass(t *testing.T) {
	if err := deputy.Admit("chat", "pass"); err == nil || !strings.Contains(err.Error(), "not recorded from chat") || !strings.Contains(err.Error(), "start_check") {
		t.Errorf("a pass from chat: %v", err)
	}
	for _, v := range []string{"fail", "cannot_check"} {
		if err := deputy.Admit("chat", v); err != nil {
			t.Errorf("%s from chat refused: %v", v, err)
		}
	}
	for _, v := range deputy.Verdicts {
		if err := deputy.Admit("check", v); err != nil {
			t.Errorf("%s from a check run refused: %v", v, err)
		}
	}
	if deputy.Admit("check", "ok") == nil || deputy.Admit("step", "fail") == nil {
		t.Error("an unknown verdict or a run kind that is not chat or check was admitted")
	}
}

// B1 fix2 item 1: a claimed web pass waits until the proxy log has been read past the run's window; then the observation decides; a log never read in time is cannot_check in words.
func TestAClaimedWebPassSettlesOnlyOnTheReadLog(t *testing.T) {
	w := 10 * time.Minute
	if _, _, settled := deputy.ClaimOutcome(false, true, false, "site.test", w); settled {
		t.Error("a claim settled before the log was read past the run's window")
	}
	if v, _, ok := deputy.ClaimOutcome(true, true, false, "site.test", w); v != "pass" || !ok {
		t.Errorf("covered and seen: %s %v", v, ok)
	}
	if v, why, ok := deputy.ClaimOutcome(true, false, false, "site.test", w); v != "cannot_check" || !ok || why != "no observed request to site.test from this check run" {
		t.Errorf("covered, not seen: %s %q %v", v, why, ok)
	}
	if v, why, ok := deputy.ClaimOutcome(false, false, true, "site.test", w); v != "cannot_check" || !ok || !strings.Contains(why, "not read within 10m0s") {
		t.Errorf("overdue: %s %q %v", v, why, ok)
	}
}

// The one line of a project with no environment (design fn-projenv 7: the check runs in the project's env).
func TestTheNoEnvLine(t *testing.T) {
	if got := deputy.OffLine("demo-site"); got != "Done checks are off for demo-site: it has no environment; give it one on the project's Environment tab" {
		t.Errorf("%q", got)
	}
}

// A check run's typed result is its verdict: the words of submit_result, could_not_finish read as cannot_check, ruled_out as the evidence lines; no result is no verdict.
func TestAResultIsReadAsTheChecksVerdict(t *testing.T) {
	for _, c := range []struct{ raw, verdict, summary, evidence string }{
		{`{"verdict":"pass","summary":" Saw it. ","ruled_out":["GET / 200","footer"]}`, "pass", "Saw it.", "GET / 200\nfooter"},
		{`{"verdict":"could_not_finish","summary":"no browser"}`, "cannot_check", "no browser", ""},
		{`{"verdict":"approve"}`, "approve", "", ""},
		{`{"summary":"no verdict"}`, "", "no verdict", ""},
		{``, "", "", ""},
		{`not json`, "", "", ""},
	} {
		v, s, e := deputy.ResultVerdict([]byte(c.raw))
		if v != c.verdict || s != c.summary || e != c.evidence {
			t.Errorf("%s: %q %q %q", c.raw, v, s, e)
		}
	}
}
