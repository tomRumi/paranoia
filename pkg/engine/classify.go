package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/runlimit"
	"agent_orchestrator/pkg/store"
)

// What one look at a running container decides (design 4.3 "running", exit table 4.5): a pure function of what was seen, no database and no clock of its own, so a
// test walks the table. applyOutcome acts on the outcome in the card's transaction; nothing else decides a run's fate.
const ( // what the card does next
	thenPoll     = "poll"     // the run goes on: look again soon
	thenAsk      = "ask"      // podman did not answer: leave the run alone and ask again
	thenBlock    = "block"    // Blocked, with tag and words
	thenRetry    = "retry"    // an infrastructure failure: start a fresh run if the node has retries left, else Blocked (tag, words)
	thenWait     = "wait"     // the provider asked for a pause
	thenAdvance  = "advance"  // the run finished well: route by its verdict
	thenNudge    = "nudge"    // the run ended its turn with no result submitted: it is asked once, in the same session, before the card is Blocked
	thenPark     = "park"     // the run finished its turn with a question open for the owner: the card waits for the answer (design 5.5)
	thenResearch = "research" // the run finished its turn to wait for the researcher: the card waits for it (research.go)
)

type ending struct{ status, tag, reason string }

type outcome struct {
	hold    *hold.State // the hold this run's ending set (holdAfter)
	end     *ending     // how the run ends; nil when it goes on
	exit    bool        // record the container's exit code and result with the ending
	then    string
	tag     string     // thenBlock, thenRetry: the Blocked tag
	why     string     // thenBlock, thenRetry: the words; thenWait: what the provider said
	fix     *ready.Fix // thenBlock: the page that fixes the stop, recorded with the block (the card, its tile and the run page link to it)
	note    string     // thenRetry: the history row when a retry follows
	verdict string     // thenAdvance
	summary string
	limit   *runlimit.Hit // the container limit the run reached and ended badly on (PAR-231): told, never decides anything
}

// seen is everything a decision needs.
type seen struct {
	run   *liveRun
	st    contract.ContainerState
	asked error // podman did not answer
	now   time.Time
	grace time.Duration // how long a created container may be a start in flight
	node  string        // the node's name, for the words
	// tookBack: the container had exited and its work could not be taken back into the project's repository (an error, or the step's time ran out). nil: it was, or there was none to take.
	tookBack error
	// question: the run left a question open for the owner (ask_owner), found by the caller in the database. Only an exit 0 turns it into a park.
	question bool
	// research: the run's agent waits for the researcher (research.go). Only an exit 0 with no result turns it into a park.
	research bool
	// hung: the words of pkg/progress, set by the look when a live run is to be stopped (no progress for N minutes, or past the horizon); "" otherwise.
	hung    string
	hungTag string // the Blocked tag for it: AGENT (no progress) or OWNER (the horizon)
	// refusal: the typed problem the broker recorded on the run when it refused a submit for the project's configuration (run.refused), read by the caller only when the harness exited 13.
	refusal *ready.Problem
	slug    string // the card's project, for the address of the page that fixes a stop
	// disk: the disk guard ended this run (disk.go).
	disk *runlimit.Hit
}

func classify(s seen) outcome {
	o := decide(s)
	if s.disk != nil && s.asked == nil && !(s.hung != "" && up(s.st)) { // the run's two limits still stop one the guard could not
		o = diskEnding(s)
	}
	if o.limit = limitReached(s); o.limit != nil && s.tookBack == nil && s.disk == nil && o.fix == nil && runlimit.Href(s.slug) != "" { // a block then links to where the limits are set
		o.fix = &ready.Fix{Href: runlimit.Href(s.slug), Label: runlimit.Label}
	}
	return o
}

// exitCode is the code a run is read by: what the agent handed in counts, whatever the model said after; a cap with a question open stays a cap.
func exitCode(s seen) int {
	st := s.st
	if resultStands(st.ExitCode, st.Report) && (handedIn(st.Result) || s.question && st.ExitCode != 15) {
		return 0
	}
	return st.ExitCode
}

// limitReached names a limit only for a run that ended badly: exit 13, 137, 143 or one the table does not know. An exit 13 with a cause of its own (a refused submit, an unknown model) keeps that cause.
func limitReached(s seen) *runlimit.Hit {
	if s.asked != nil || !s.st.Exists || s.st.Status == "running" || s.st.Status == "created" || s.st.Status == "stopping" || s.st.Status == "paused" {
		return nil
	}
	switch code := exitCode(s); code {
	case 0, 2, 10, 11, 12, 15:
		return nil
	case 13:
		if s.refusal != nil || blockfix.SaidUnknownModel(s.st.Report) {
			return nil
		}
	}
	if h, ok := runlimit.Reached(s.st); ok {
		return &h
	}
	return nil
}

// decide is the exit table.
func decide(s seen) outcome {
	r, st := s.run, s.st
	switch {
	case s.asked != nil:
		// Only an authoritative "this container does not exist" means missing (G3). An error, a hang, a warning in place of the state proves nothing.
		return outcome{then: thenAsk}
	case !st.Exists:
		return outcome{end: &ending{"lost", "INFRA", "container vanished"}, then: thenBlock, tag: "INFRA", why: fmt.Sprintf("Container %s vanished (removed by someone else, or lost in a restore). Press Re-run.", r.Name)}
	case st.Status == "created" && r.StartedAt != nil && s.now.Sub(*r.StartedAt) > s.grace:
		// created and never started, long after the start: it will never run
		return outcome{end: &ending{"failed", "INFRA", "container was created and never started"}, then: thenRetry, tag: "INFRA",
			why: "The container was created and never started, and the retries are used up.", note: "the container was created and never started, trying again"}
	case st.Status == "running" || st.Status == "created" || st.Status == "stopping" || st.Status == "paused":
		if s.hung != "" && !naive.On("hungcheck") { // A10 switches the rule off
			return outcome{end: &ending{"timeout", s.hungTag, s.hung}, then: thenBlock, tag: s.hungTag, why: fmt.Sprintf("The run at %s was stopped: %s.", s.node, s.hung)}
		}
		return outcome{then: thenPoll}
	}
	// exited
	code := exitCode(s)
	stopped := func(status, tag, reason, why string) outcome {
		return outcome{end: &ending{status, tag, reason}, exit: true, then: thenBlock, tag: tag, why: why}
	}
	if s.tookBack != nil { // before the exit code is read: the work is the card's, whatever the run said, and the next agent must not start without it
		var af interface{ AgentFault() bool } // work the agent left outside the card's branch (pkg/gitsync AgentWorkError) is the agent's doing: nothing in the setup is wrong, and Re-run asks the agent again
		if errors.As(s.tookBack, &af) && af.AgentFault() {
			return stopped("failed", "AGENT", "work not committed: "+s.tookBack.Error(), "The agent did not commit its work: "+s.tookBack.Error()+". The files are still in the agent's own copy. Re-run asks the agent again, and the delta tells it what was left.")
		}
		return stopped("failed", "INFRA", notTakenBack, takeBackWords(s.tookBack, accepted(code, st.Result), s.question))
	}
	switch {
	case code == 0 && s.question: // the turn ended, and it ended by asking: no verdict is expected (design 4.5 exit table, 5.5)
		return outcome{end: &ending{"parked", "", "waiting for the owner's answer"}, exit: true, then: thenPark}
	case code == 0:
		var res reported
		switch {
		case (len(st.Result) == 0 || json.Unmarshal(st.Result, &res) != nil || res.Verdict == "") && s.research:
			return outcome{end: &ending{"parked", "", researchWait}, exit: true, then: thenResearch}
		case len(st.Result) == 0 || json.Unmarshal(st.Result, &res) != nil || res.Verdict == "":
			o := stopped("failed", "AGENT", "Harness ended without a typed result, exit 0", "The run ended without a typed result (no verdict). Re-run it or move the card.")
			o.then = thenNudge
			return o
		case res.Verdict == graph.CouldNotFinish: // no automatic retry: the agent said it cannot
			return couldNotFinish(s.slug, res.Cause, res.Needs, res.Summary, res.Missing)
		}
		return outcome{end: &ending{"ok", "", ""}, exit: true, then: thenAdvance, verdict: res.Verdict, summary: res.Summary}
	case code == 15:
		return stopped("stopped", "AGENT", "stopped at a cap", capWords(st.Report))
	case code == 2 || code == 10 || code == 11:
		why := map[int]string{2: "Contract error: the harness did not follow the contract.", 10: "Session missing: the harness could not resume.", 11: fmt.Sprintf("Authentication failed with provider %s: check its key. Fix it, then Re-run.", r.Provider) + providerSaid(st.Report)}[code]
		return stopped("failed", "INFRA", why, why)
	case code == 12:
		return outcome{end: &ending{"failed", "INFRA", "rate limit or overload"}, exit: true, then: thenWait, why: strings.TrimSpace(providerSaid(st.Report))}
	case code == 13 || ((code == 137 || code == 143) && !st.OOMKilled):
		// 143 has no cancel behind it (a cancel ends the run in its own transaction): someone ran podman stop, or the host is shutting down. Like 137 it is an
		// infrastructure event, retried within node.retries (design 4.5), never counted against the agent.
		if code == 13 && s.refusal != nil { // the harness gave up because the broker refused its pass for the project's configuration: a retry meets the same refusal, so the card stops with the refusal's own sentence (its fix link is recorded with the block)
			o := stopped("failed", "INFRA", s.refusal.Text, s.refusal.Text)
			o.fix = s.refusal.Fix
			return o
		}
		if code == 13 && blockfix.SaidUnknownModel(st.Report) {
			return unknownModel(r.Provider, r.Model)
		}
		if code == 13 {
			return outcome{end: &ending{"failed", "INFRA", "harness crash (exit 13)"}, exit: true, then: thenRetry, tag: "INFRA", why: "The harness failed (exit 13) and the retries are used up.",
				note: "infrastructure failure (exit 13), trying again"}
		}
		return outcome{end: &ending{"failed", "INFRA", fmt.Sprintf("stopped from outside (exit %d: podman stop, a kill, or a host shutdown)", code)}, exit: true, then: thenRetry, tag: "INFRA",
			why:  fmt.Sprintf("The run was stopped from outside (exit %d: podman stop, a kill, or a host shutdown) and the retries are used up. Press Re-run.", code),
			note: fmt.Sprintf("infrastructure failure (exit %d), trying again", code)}
	case code == 137 && st.OOMKilled:
		return stopped("failed", "INFRA", "out of memory", "The container ran out of memory; raise the env's memory limit.")
	}
	return stopped("failed", "INFRA", fmt.Sprintf("unknown exit %d", code), fmt.Sprintf("The harness ended with exit %d, which is not in the exit table.", code))
}

// unknownModel stops the card at once: the same name gets the same answer, so there is no retry.
func unknownModel(provider, model string) outcome {
	why := blockfix.UnknownModel(provider, model)
	href, label := blockfix.ModelsPage(provider)
	return outcome{end: &ending{"failed", "INFRA", why}, exit: true, then: thenBlock, tag: "INFRA", why: why, fix: &ready.Fix{Href: href, Label: label}}
}

// reported is the typed result a harness that exited 0 left: the verdict and, for could_not_finish, the cause, what is needed and the programs the environment lacks.
type reported struct {
	Verdict string   `json:"verdict"`
	Summary string   `json:"summary"`
	Cause   string   `json:"cause"`
	Needs   string   `json:"needs"`
	Missing []string `json:"missing"`
}

// couldNotFinish maps the agent's typed cause (the broker requires cause and needs) onto the Blocked tag, and the tile's words are needs. The run itself ends failed/AGENT: runs have no OWNER tag, and a cause the agent
// chose (infra too) is its own word, tagged INFRA only when the product itself saw a setup problem (exit codes, readiness) or the agent named the programs its environment lacks (missing):
// that is the image's gap, whatever the program or the stack, and the block records the Image page's recipe section as its fix.
func couldNotFinish(slug, cause, needs, summary string, missing []string) outcome {
	if needs = strings.TrimSpace(needs); needs == "" {
		needs = summary
	}
	tag, runTag, why := "AGENT", "AGENT", "The agent could not finish: "+needs
	switch cause {
	case "infra":
		if names := programNames(missing); names != "" && slug != "" {
			href, label := blockfix.ImageRecipe(slug)
			return outcome{end: &ending{"failed", "INFRA", store.MissingProgramRun + names}, exit: true, then: thenBlock, tag: "INFRA", fix: &ready.Fix{Href: href, Label: label},
				why: store.MissingProgramBlock + names + ", which the agent needs: " + strings.TrimRight(needs, ". ") + "."}
		}
		// the agent's word that the setup lacks something: the product's own check ran before the run started and found no problem (a run with one does not start), so nothing is labelled a setup problem here
		tag, runTag, why = "AGENT", "AGENT", "The agent says the setup lacks something it needs: "+needs+". That is the agent's own report; the product has not judged it."
	case "owner":
		tag, why = "OWNER", "Waits for you: "+needs
	}
	return outcome{end: &ending{"failed", runTag, "the agent says it could not finish: " + needs}, exit: true, then: thenBlock, tag: tag, why: why}
}

// programNames is the programs a report names as missing, trimmed and without blanks, as one list for the words ("pytest, cargo").
func programNames(missing []string) string {
	var out []string
	for _, m := range missing {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return strings.Join(out, ", ")
}

// providerSaid is what the provider answered, in its own words: the harness puts the failed call's error text (the response body) in the report's summary. "" when there is none.
func providerSaid(report json.RawMessage) string {
	var r struct {
		Summary string `json:"summary"`
	}
	if len(report) == 0 || json.Unmarshal(report, &r) != nil {
		return ""
	}
	if s := strings.Join(strings.Fields(r.Summary), " "); s != "" {
		return " The provider said: " + s
	}
	return ""
}

// capWords is the card's sentence for a run that stopped at a cap (design 8.4): which cap, after how many turns, and the last thing the agent said, from the harness's own report. A
// report that is missing, is not JSON or names no cap gets the generic sentence: the card never claims what it was not told.
func capWords(report json.RawMessage) string {
	const generic = "The agent stopped at a cap and left a report. Re-run continues it."
	var r struct {
		Stop    string `json:"stop_reason"`
		Turns   int    `json:"turns"`
		Summary string `json:"summary"`
	}
	if len(report) == 0 || json.Unmarshal(report, &r) != nil {
		return generic
	}
	which, ok := map[string]string{"turn_cap": "the turn cap", "context": "the context limit"}[r.Stop]
	if !ok {
		return generic
	}
	w := "Stopped at " + which
	if r.Stop == "turn_cap" && r.Turns > 0 {
		w += fmt.Sprintf(" after %d turns", r.Turns)
	}
	w += "."
	if s := strings.Join(strings.Fields(r.Summary), " "); s != "" {
		w += " Last statement: " + strings.TrimRight(cut.Keep(s), ". ") + "."
	}
	return w + " Re-run continues it."
}

// mayHaveAsked says whether a run with this ending may have ended its turn by asking the owner: it ended well, or its result stands and it was not stopped at a cap.
func mayHaveAsked(code int, report json.RawMessage) bool {
	return code == 0 || code != 15 && resultStands(code, report)
}

// limitMet is the model limit a run ended on: only the harness's exit 12 says so, whatever a report claims.
func limitMet(code int, report json.RawMessage) *hold.Limit {
	if code != 12 {
		return nil
	}
	return hold.FromReport(report)
}
