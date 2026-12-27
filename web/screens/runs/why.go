package runs

import (
	"regexp"
	"strings"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/runlimit"
)

// whyIn is what the run page knows about how a run ended.
type whyIn struct {
	Status, Tag, Reason            string        // the run's status, its failure tag (INFRA, AGENT, OWNER) and the reason the engine wrote
	Project, Agent, Card, Provider string        // where the fix pages are
	ImageChanged                   bool          // the project's image is no longer the one this run had
	FixHref, FixLabel              string        // the page the card's block recorded (cards.blocked_fix), the one the card and its tile link to; "" when none
	Limit                          *runlimit.Hit // the container limit the run reached and ended badly on (runs.limit_hit); nil when none
}

// why is how a run ended in the owner's words: one or two plain sentences, the page that fixes it (Href, Label; "" when there is nothing to fix) and whether a Re-run can help before
// anything is fixed (a run that ended for a reason of the box or the configuration fails the same way again).
type why struct {
	Words, Href, Label string
	RerunHelps         bool
}

// A rule reads one class of reason; the first that matches speaks. The raw reason stays on the page behind "Details".
type rule struct {
	match *regexp.Regexp
	say   func(in whyIn) why
}

var rules = []rule{
	{regexp.MustCompile(`(?i)work not committed`), func(in whyIn) why { // the agent left its work outside the card's branch: nothing in the setup to fix (a run recorded before this said INFRA, and reads the same)
		return why{"The agent left its work uncommitted, so it was not handed on. The files are still in its own copy: Re-run asks the agent again to commit them.", cardPage(in), "Open the card", true}
	}},
	{regexp.MustCompile(`(?i)^the agent says it could not finish`), func(in whyIn) why { // the agent's own report (cause infra, owner or agent): said as its word, with nothing of the setup to fix
		return why{"The agent says it could not finish: " + strings.Trim(in.Reason[len("the agent says it could not finish"):], ": .") + ". That is the agent's own report; the product has not judged it. Open the card to answer it or Re-run.", cardPage(in), "Open the card", true}
	}},
	{regexp.MustCompile(`^the environment lacks a program: (.+)$`), func(in whyIn) why { // the run's environment lacks what the agent needs: the image's recipe adds it, and a Re-run on the same image ends the same way
		h, l := blockfix.ImageRecipe(in.Project)
		w := "The run's environment lacks " + strings.TrimPrefix(in.Reason, "the environment lacks a program: ") + ", which the agent needs."
		if note := blockfix.SameImageNote(in.ImageChanged); note != "" {
			w += " " + note
		}
		return why{w, h, l, in.ImageChanged}
	}},
	{regexp.MustCompile(`(?i)skill`), func(in whyIn) why {
		return why{"A skill this agent needs is not available. Take it off the agent's Settings tab, or add its source, then Re-run the card.", "/agents/" + in.Agent + "/config#skills", "Open the agent's Skills", false}
	}},
	{blockfix.ModelUnknown, func(in whyIn) why { // a chat or check run has no failure tag and no card: the reason alone leads to the page
		h, l := blockfix.ModelsPage(in.Provider)
		return why{in.Reason, h, l, false}
	}},
	{regexp.MustCompile(`does not hold the (revision|running version)`), func(in whyIn) why {
		return why{"The source project does not hold the version Paranoia is running. Choose another on the deputy-owner's settings, or none.", "/settings/deputy", "Open the Deputy-owner settings", false}
	}},
	{regexp.MustCompile(`cannot run in the image of the environment`), func(in whyIn) why { // the finding names the image and the program it lacks
		w := why{Words: in.Reason[strings.Index(in.Reason, "Harness "):]}
		if in.Project != "" {
			w.Href, w.Label = "/projects/"+in.Project+"/environment/image", "Open the image"
		}
		return w
	}},
	{blockfix.ImageNotBuilt, func(in whyIn) why {
		h, l := blockfix.For(in.Tag, in.Project, in.Reason)
		then := "then send the message again."
		if in.Card != "" {
			then = "then press Re-run on the card."
		}
		return why{"The run could not start: an image it needs is not built on this machine. Open the Health page to build it, " + then, h, l, false}
	}},
	{regexp.MustCompile(`(?i)authentication failed with provider|refused its key`), func(in whyIn) why {
		return why{"The model provider refused its key. Replace the key on the provider's page, then Re-run the card.", "/integrations/providers/" + in.Provider, "Open the provider", false}
	}},
	{regexp.MustCompile(`(?i)no environment`), func(in whyIn) why {
		return why{"The project has no environment, so there is nothing to run the agent in. Open the project's Container tab to give it one, then press Re-run on the card.", "/projects/" + in.Project + "/container", "Open the Container", false}
	}},
}

// explain turns how a run ended into words and a link. A run that went well has none. A limit of the container is said first and links to where the limits are set; a stop with a cause and
// a page of its own (work that was not taken back or committed, another recorded page) keeps them and has the limit said after.
func explain(in whyIn) why {
	limits := runlimit.Href(in.Project)
	if in.FixHref == limits { // the block's link to the limits is the limit's own (below), never a reason to show the raw one
		in.FixHref = ""
	}
	w := words(in)
	if in.FixHref != "" && w.Href != "" && w.Href != cardPage(in) && w.Href != in.FixHref { // a stop with a setup page: the recorded one wins over the default
		w.Href, w.Label = in.FixHref, in.FixLabel
		if in.Reason != "" && in.Tag == "INFRA" { // the finding's own sentence says what to do there; the default sentence points elsewhere
			w.Words = in.Reason
		}
	}
	if in.Limit == nil || w.Words == "" {
		return w
	}
	said := strings.ToLower(in.Reason)
	if in.FixHref != "" || strings.Contains(said, "work not taken back") || strings.Contains(said, "work not committed") {
		w.Words += " " + in.Limit.Words()
		return w
	}
	out := why{Words: in.Limit.Words(), RerunHelps: true}
	if limits != "" && in.Limit.Limit() {
		out.Href, out.Label = limits, runlimit.Label
	}
	return out
}

func words(in whyIn) why {
	if in.Status == "ok" || in.Status == "starting" || in.Status == "running" {
		return why{}
	}
	switch in.Status {
	case "parked":
		if strings.Contains(in.Reason, "researcher") {
			return why{"The agent asked the researcher and ended its turn. The card goes on when the research ends.", cardPage(in), "Open the card", false}
		}
		return why{"The agent asked a question and waits for your answer.", "/inbox", "Open the Inbox", false}
	case "cancelled":
		return why{"The run was cancelled. Open the card to Re-run it or move it on.", cardPage(in), "Open the card", true}
	}
	for _, r := range rules {
		if r.match.MatchString(in.Reason) {
			return r.say(in)
		}
	}
	if in.Tag == "INFRA" {
		h, l := blockfix.For(in.Tag, in.Project, in.Reason)
		return why{"The run stopped because of a setup problem, not because of the agent. See what each run gets and fix what it lacks, then Re-run the card.", h, l, false}
	}
	card := cardPage(in)
	if strings.Contains(strings.ToLower(in.Reason), "without a typed result") {
		return why{"The agent finished without reporting a result. Open the card to Re-run it or move it on.", card, "Open the card", true}
	}
	return why{"The run stopped before it finished. Open the card to see what the agent did, then Re-run it or move it on.", card, "Open the card", true}
}

// cardPage is the page of the run's card (its project's page for a run with no card).
func cardPage(in whyIn) string {
	if in.Card == "" {
		return "/projects/" + in.Project
	}
	return "/card/" + in.Card
}

// tagWords is a failure tag as a word the owner knows.
func tagWords(tag string) string {
	switch tag {
	case "INFRA":
		return "setup problem"
	case "AGENT":
		return "the agent stopped"
	case "OWNER":
		return "needs the owner"
	}
	return strings.ToLower(tag)
}
