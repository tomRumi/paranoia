package runs

import (
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/runlimit"
)

// Journey 4, step 4.5: "Why it ended" is one plain sentence and a link to the page that fixes it, never the raw log; Re-run is the primary action only when a re-run can help.
func TestWhyItEndedIsAPlainSentenceWithALinkToTheFix(t *testing.T) {
	for _, c := range []struct {
		name         string
		in           whyIn
		href         string
		rerunHelps   bool
		wantInWords  string
		wantInLabel  string
		rawNotInText []string
	}{
		{"the git helper's image is not built", whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Card: "JR-1",
			Reason: `The git helper could not bring the card's branch to this agent's copy: exit status 125: Error: Trying to pull localhost/ao-tools-build:1 ... dial tcp 127.0.0.1:443: connect: connection refused`},
			"/health#box-images", false, "image", "Health", []string{"exit status", "dial tcp", "125"}},
		{"the provider refused its key", whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Provider: "openrouter", Reason: "Authentication failed with provider openrouter: check its key. Fix it, then Re-run."},
			"/integrations/providers/openrouter", false, "key", "provider", nil},
		{"a skill is missing", whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Reason: "prepare: skills: The skill no-such-source/no-such-skill cannot be given: it names the skill source no-such-source, which does not exist."},
			"/agents/engineer/config#skills", false, "skill", "agent", []string{"prepare:"}},
		{"no environment", whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Reason: "The project has no environment. Give it one on the project's Environment tab, then Re-run."},
			"/projects/jr1/container", false, "environment", "Container", nil},
		{"any other setup failure", whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Reason: "container vanished: exit 137 signal: killed"},
			"/projects/jr1/environment/plan", false, "setup", "what each run gets", []string{"137", "signal"}},
		{"the agent ended without a result", whyIn{Status: "failed", Tag: "AGENT", Project: "jr1", Agent: "engineer", Card: "JR-1", Reason: "Harness ended without a typed result, exit 0"},
			"/card/JR-1", true, "without", "card", []string{"exit 0"}},
		{"a chat run's provider does not know the model", whyIn{Status: "failed", Project: "system", Agent: "deputy-owner", Provider: "claude-max", Reason: blockfix.UnknownModel("claude-max", "claude-opus-9")},
			"/integrations/providers/claude-max/models", false, "claude-opus-9", "Models", nil},
		{"a chat run's source project lacks the running version (a run of before this was only said)", whyIn{Status: "failed", Project: "", Agent: "deputy-owner",
			Reason: "the run could not start: The git helper could not bring the card's branch to this agent's copy: gitsync snapshot: exit status 10: the project repository does not hold the revision abc"},
			"/settings/deputy", false, "source project", "Open", []string{"card", "image", "exit status"}},
		{"a chat run's image lacks a program", whyIn{Status: "failed", Project: "system", Agent: "deputy-owner",
			Reason: "the run could not start: Harness claude cannot run in the image of the environment deputy-ops (version 2, alpine): the image has no bash, which the harness needs."},
			"/projects/system/environment/image", false, "has no bash", "image", []string{"card's branch", "not built"}},
		{"a chat run whose image is not built", whyIn{Status: "failed", Project: "system", Agent: "deputy-owner",
			Reason: "the run could not start: The image localhost/ao-tools-review:2 of this run's environment is not built on this machine. Build it on the Health page."},
			"/health#box-images", false, "image", "Health", []string{"card", "Re-run"}},
	} {
		w := explain(c.in)
		if !strings.Contains(strings.ToLower(w.Words), c.wantInWords) || w.Href != c.href || w.RerunHelps != c.rerunHelps || !strings.Contains(strings.ToLower(w.Label), strings.ToLower(c.wantInLabel)) {
			t.Errorf("%s: %+v", c.name, w)
		}
		for _, raw := range c.rawNotInText {
			if strings.Contains(w.Words, raw) {
				t.Errorf("%s: the words still hold %q: %q", c.name, raw, w.Words)
			}
		}
		if !regexp.MustCompile(`[.!]$`).MatchString(w.Words) || strings.Count(w.Words, ". ") > 2 {
			t.Errorf("%s: not a short plain sentence or two: %q", c.name, w.Words)
		}
	}
	if w := explain(whyIn{Status: "ok"}); w.Words != "" {
		t.Errorf("a run that went well says why it ended: %+v", w)
	}
}

// The run's badge is a word the owner knows, not INFRA.
func TestTheFailureBadgeIsInPlainWords(t *testing.T) {
	for tag, want := range map[string]string{"INFRA": "setup problem", "AGENT": "the agent stopped", "OWNER": "needs the owner"} {
		if got := tagWords(tag); got != want {
			t.Errorf("%s: %q, want %q", tag, got, want)
		}
	}
}

// A stop with a recorded fix shows the finding's own sentence next to the fix link, not the generic setup sentence (which points elsewhere).
func TestAStopWithARecordedFixShowsTheFindingsOwnSentence(t *testing.T) {
	reason := "The tool server acc_http_jr1 has no tool classed read, so a read-only run could use none of it. Class its read tools on the tool server's page."
	w := explain(whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Card: "JR-1", Reason: reason, FixHref: "/integrations/tools/acc_http_jr1", FixLabel: "Open the tool server"})
	if w.Words != reason || w.Href != "/integrations/tools/acc_http_jr1" || w.Label != "Open the tool server" {
		t.Errorf("got %+v", w)
	}
}

// Real run 3 (problem 10): a run whose agent left its work uncommitted was called "a setup problem, not because of the agent" with a link to what each run gets, where there is nothing to fix.
// It says what happened, that the agent's work is still in its own copy, and that Re-run asks the agent again; the page it links to is the card.
func TestARunWhoseAgentLeftItsWorkUncommittedIsNotASetupProblem(t *testing.T) {
	for _, tag := range []string{"AGENT", "INFRA"} { // the reason names the cause; a run recorded before the tag was right is read the same
		w := explain(whyIn{Status: "failed", Tag: tag, Project: "jr1", Agent: "engineer", Card: "JR-1", Reason: "work not committed: the agent left work that is not on the card branch card/JR-1"})
		lw := strings.ToLower(w.Words)
		if strings.Contains(lw, "setup problem") || !strings.Contains(lw, "commit") || !strings.Contains(lw, "re-run") || w.Href != "/card/JR-1" || !w.RerunHelps {
			t.Errorf("tag %s: %+v", tag, w)
		}
	}
}

// Real run 4 (problem 4): a run that ended because the AGENT chose cause infra (could_not_finish) was called "a setup problem, not because of the agent" and linked to what each run gets, where the product
// shows no problem. The page says whose word it is: the agent's, with what it says is missing; the page it links to is the card, where the owner answers or re-runs.
func TestARunTheAgentCalledInfraIsNotLabelledASetupProblem(t *testing.T) {
	for _, tag := range []string{"AGENT", "INFRA"} { // a run recorded before the engine stopped tagging the agent's claim INFRA reads the same
		w := explain(whyIn{Status: "failed", Tag: tag, Project: "jr1", Agent: "engineer", Card: "JR-1", Reason: "the agent says it could not finish: a writable run on /work, to commit the change"})
		lw := strings.ToLower(w.Words)
		if strings.Contains(lw, "setup problem") || !strings.Contains(lw, "a writable run on /work") || !strings.Contains(lw, "agent") || w.Href != "/card/JR-1" {
			t.Errorf("tag %s: %+v", tag, w)
		}
	}
}

// A run that ended because its environment lacks a program links to the Image page's recipe first and says a Re-run on the same image meets the same gap (Re-run does not help); after an image
// change the page no longer warns and Re-run is the primary action. Any other INFRA stop keeps its default.
func TestARunThatLacksAProgramPointsToTheImage(t *testing.T) {
	const href = "/projects/jr1/environment/image#image-advanced"
	in := whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Agent: "engineer", Card: "JR-1", Reason: "the environment lacks a program: pytest", FixHref: href, FixLabel: "Build the image from a recipe"}
	w := explain(in)
	if w.Href != href || w.RerunHelps || !strings.Contains(w.Words, "pytest") || !strings.Contains(w.Words, "same image") {
		t.Errorf("unchanged image: %+v", w)
	}
	in.ImageChanged = true
	if w := explain(in); w.Href != href || !w.RerunHelps || strings.Contains(w.Words, "same image") || !strings.Contains(w.Words, "pytest") {
		t.Errorf("changed image: %+v", w)
	}
	in.Reason, in.FixHref, in.FixLabel, in.ImageChanged = "container vanished: exit 137", "", "", false
	if w := explain(in); w.Href != "/projects/jr1/environment/plan" || strings.Contains(w.Words, "same image") {
		t.Errorf("another setup stop is not read as an image gap: %+v", w)
	}
}

// PAR-231: a run that reached a limit says it first and links to the limits, with the block's own link to them recorded and whatever words the quoted call holds; work that was not
// taken back keeps its cause first.
func TestALimitIsSaidFirstAndLinksToTheLimits(t *testing.T) {
	h := &runlimit.Hit{Pids: true, PidsMax: 64, LastCall: `Bash {"command":"skill no environment"}`}
	limits := runlimit.Href("jr1")
	for _, in := range []whyIn{
		{Reason: "harness crash (exit 13)"}, {Reason: "harness crash (exit 13)", FixHref: limits, FixLabel: runlimit.Label}, {Reason: "unknown exit 254", FixHref: limits},
	} {
		in.Status, in.Tag, in.Project, in.Card, in.Limit = "failed", "INFRA", "jr1", "JR-1", h
		if w := explain(in); w.Words != h.Words() || w.Href != limits || !w.RerunHelps {
			t.Errorf("%q: %+v", in.Reason, w)
		}
	}
	w := explain(whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Card: "JR-1", Reason: "work not taken back: x", FixHref: limits, Limit: h})
	if strings.HasPrefix(w.Words, h.Words()) || !strings.HasSuffix(w.Words, h.Words()) || w.Href == limits {
		t.Errorf("take-back: %+v", w)
	}
}

// PAR-30: a run that only filled the disk says so and links to no limit: none of the project's limits would help.
func TestAFilledDiskIsSaidWithNoLinkToTheLimits(t *testing.T) {
	h := &runlimit.Hit{Disk: true, DiskBytes: 3 << 30, DiskFolder: "/work"}
	w := explain(whyIn{Status: "failed", Tag: "INFRA", Project: "jr1", Card: "JR-1", Reason: h.DiskWords(), Limit: h})
	if w.Words != h.DiskWords() || w.Href == runlimit.Href("jr1") || !w.RerunHelps {
		t.Errorf("%+v", w)
	}
}
