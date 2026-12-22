package wfbind

import (
	"context"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/graph"
)

// Gap is one plain thing a project lacks before it can run its workflow, and the page that fixes it.
type Gap struct {
	Text, Href string
	ToolServer bool // the gap asks the owner to choose tool servers (ToolServersNeeded reads it; never the link)
}

var (
	slotRe    = regexp.MustCompile(`server slot "([^"]+)"`)
	nodeLead  = regexp.MustCompile(`^n\d+: `)
	imageWord = regexp.MustCompile(`image digest|has no environment`)
	verbRe    = regexp.MustCompile(`does not offer "([^"]+)"`)
)

// GapsOf turns the findings of the workflow binding (one per node and slot, with node ids and the project's slug in front) into the few things an owner can act on: the tool servers
// the steps call and no environment answer chooses, the image, the code host or connector, and anything else the engine says, each linked to the page that fixes it. Never a node id.
func GapsOf(slug string, fs []graph.Finding) []Gap {
	var slots, other, verbs []string
	var image, conn, target bool
	var evidence, goals []string
	for _, f := range fs {
		t := strings.TrimPrefix(f.Text, slug+": ")
		switch {
		case f.Code == graph.CodeGoals:
			goals = append(goals, t)
		case f.Code == graph.CodeEvidenceKind:
			evidence = append(evidence, t)
		case slotRe.MatchString(t):
			if n := slotRe.FindStringSubmatch(t)[1]; n == "target" { // answered by the project's targets, on their own tab
				target = true
			} else if !contains(slots, n) {
				slots = append(slots, n)
			}
		case imageWord.MatchString(t):
			image = true
		case strings.Contains(t, "connector"):
			conn = true
			if m := verbRe.FindStringSubmatch(t); m != nil && !contains(verbs, m[1]) {
				verbs = append(verbs, m[1])
			}
		default:
			other = append(other, nodeLead.ReplaceAllString(t, ""))
		}
	}
	home := "/projects/" + slug
	var out []Gap
	if target {
		out = append(out, Gap{Text: "The steps work on the project's targets, and it has none yet. Add a target for the agents to work on.", Href: home + "/targets"})
	}
	if len(slots) > 0 {
		out = append(out, Gap{Text: "Choose the tool servers the steps call (" + strings.Join(slots, ", ") + "): the environment has not chosen one for each yet.", Href: home + "/container#env-slots", ToolServer: true})
	}
	if image {
		out = append(out, Gap{Text: "The project has no image pinned yet. Open the Image page to pin or build one for its agents to run in.", Href: home + "/environment/image"})
	}
	if conn {
		text := "Pick a code host or connector: the workflow keeps restore points or publishes, and needs one to do it."
		if len(verbs) > 0 { // there is one, but it cannot do what the steps ask: say what it lacks
			text = "The project's connector does not offer " + strings.Join(verbs, ", ") + ", which the workflow needs. Pick a code host or connector that does."
		}
		out = append(out, Gap{Text: text, Href: home + "/settings"})
	}
	for _, t := range evidence { // the sentence is the owner's own (pkg/proof Unjudgeable); the link is the field itself
		out = append(out, Gap{Text: t, Href: home + "/settings#evidence_kind"})
	}
	for _, t := range goals {
		out = append(out, Gap{Text: t, Href: home + "/settings#goals"})
	}
	for _, o := range other {
		out = append(out, Gap{Text: strings.ToUpper(o[:1]) + o[1:] + ".", Href: home + "/workflow"})
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ToolServersNeeded says whether the project's workflow calls a tool server slot that no environment answer fills: the one gap that asks the owner for a tool server. The Setup list reads it
// (a step nothing asks for is optional), and the project's page lists the same gap (GapsOf). It cannot tell: needed.
func ToolServersNeeded(ctx context.Context, q Querier, slug string) bool {
	fs, err := Status(ctx, q, slug, Offer{})
	if err != nil {
		return true
	}
	for _, g := range GapsOf(slug, fs) {
		if g.ToolServer {
			return true
		}
	}
	return false
}
