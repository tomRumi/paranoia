package engine

// What the owner is asked at a gate is the decision of the run that brought the card there (pkg/decision). Where no agent handed one in, and for the engine's own questions, the parts are
// written here from the workflow and the answer words, when the page is drawn: a request opened before the update is read the same way.

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/graph"
)

// gateDecision is the decision of the latest finished run of this placement, when that run's verdict is what brought the card to gate n. A run made before a hand move of the card is not
// used: what it asked about may not be what the card carries now. Nothing (nil, 0) when there is none or it is not whole.
func (e *eng) gateDecision(tx Tx, c *card, g *graph.Graph, n *graph.Node) (json.RawMessage, int64) {
	if n.Type == graph.Checks {
		return e.escalation(tx, c, g, n)
	}
	var run int64
	var node, verdict string
	var raw []byte
	err := tx.QueryRow(tx.ctx, `SELECT r.id, coalesce(r.node_id,''), coalesce(r.result->>'verdict',''), coalesce(r.result->'decision','null') FROM ao.runs r
		WHERE r.card_id=$1 AND r.status='ok' AND r.result IS NOT NULL AND r.run_key LIKE $2
		AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=r.card_id AND h.action IN ('card.moved','card.placed') AND h.at > r.created_at)
		ORDER BY r.id DESC LIMIT 1`, c.ID, fmt.Sprintf("card:%s:p%d:%%", c.UID, c.Placement)).Scan(&run, &node, &verdict, &raw)
	if err == pgx.ErrNoRows {
		return nil, 0
	} else if err != nil {
		panic(err)
	}
	if gate, ok := g.OwnerGateAfter(node, verdict); !ok || gate != n.ID {
		return nil, 0
	}
	d := decision.Parse(raw)
	if len(d.Missing(true)) > 0 {
		return nil, 0
	}
	out, _ := json.Marshal(d)
	return out, run
}

// GateLeads says where Approve and Send back really lead from gate n, read from the workflow and never from an agent's words.
func GateLeads(g *graph.Graph, n *graph.Node, owner string) (goOn, sendBack string) {
	stage := func(id string) string {
		for _, s := range g.Stages() {
			if s.Key == g.StageOf(id) {
				return s.Name
			}
		}
		return ""
	}
	goOn = "The card goes on."
	seen := map[string]bool{}
	for at := n.ID; ; {
		e, ok := g.EdgeOf(at, graph.Next)
		if !ok || seen[e.To] {
			break
		}
		at, seen[e.To] = e.To, true
		m := g.Node(at)
		if m.Type == graph.Stage {
			goOn = "The card goes on to " + m.Cfg.Name + "."
		} else if m.Type == graph.Connector && m.Cfg.Action == "publish" {
			goOn = "Next: " + m.Cfg.Name + ", which changes the target."
		} else if m.Type == graph.Agent {
			goOn = fmt.Sprintf("The card goes on to %s: %s (%s).", stage(at), m.Cfg.Name, m.Cfg.Agent)
		} else {
			continue
		}
		break
	}
	sendBack = "This workflow has no way back from here: the card stops in Blocked."
	if e, ok := g.EdgeOf(n.ID, graph.Back); ok {
		m := g.Node(e.To)
		switch {
		case m.Type == graph.Agent:
			sendBack = fmt.Sprintf("Back to %s: %s (%s), with the words of %s. Then %s is asked again.", stage(m.ID), m.Cfg.Name, m.Cfg.Agent, owner, owner)
		case m.Cfg.Name != "":
			sendBack = fmt.Sprintf("Back to %s, with the words of %s. Then %s is asked again.", m.Cfg.Name, owner, owner)
		}
	}
	return goOn, sendBack
}

// UndecidedGate is what a gate shows when no agent handed in a decision: what Approve and Send back lead to.
func UndecidedGate(g *graph.Graph, n *graph.Node, title, owner string) decision.Decision {
	goOn, back := GateLeads(g, n, owner)
	return decision.Decision{What: fmt.Sprintf("%s: may “%s” pass?", n.Cfg.Name, title), Why: "The card waits at this gate. No agent handed in a decision for it, so read the card and its evidence.",
		Options: []decision.Option{{Label: "Approve", Consequence: goOn, LeadsTo: decision.GoOn}, {Label: "Send back", Consequence: back, LeadsTo: decision.SendBack}}}
}

// engineParts are the parts of the engine's own answer words (askOwner keeps the words themselves in the options column).
var engineParts = map[string]decision.Option{
	"continue":      {Consequence: "The count that ran out (review rounds, or conflicts with the base branch) starts again, the other one stays, and the work goes back as it was about to.", Pros: "The card can still finish.", Cons: "It may go round again without getting better.", CostRisk: "More agent runs.", Undo: "Yes: {owner} can stop it later."},
	"stop":          {Consequence: "The card stays in Blocked until someone moves it.", Pros: "Nothing more is spent on it.", Cons: "The work is not finished.", CostRisk: "No cost.", Undo: "Yes: {owner} can move the card again."},
	"restore":       {Consequence: "The target is put back to the point taken before the publish.", Pros: "What was there before works again.", Cons: "The change is gone from the target, and so is anything written there since.", CostRisk: "Data written since the publish is lost.", Undo: "The change has to be published again."},
	"keep":          {Consequence: "The change stays on the target as it is.", Pros: "Nothing is lost.", Cons: "What was found wrong stays live.", CostRisk: "The target may stay broken until it is fixed.", Undo: "The restore point stays."},
	"mark done":     {Consequence: "The publish counts as done and the card goes on.", Pros: "Nothing is published twice.", Cons: "If it did not happen, the change is missing.", CostRisk: "No cost if the change is really there: {owner} looks first.", Undo: "No."},
	"publish again": {Consequence: "The publish is called once more.", Pros: "The change gets there if it had not.", Cons: "If it had, it is published twice.", CostRisk: "A second publish of the same change.", Undo: "With the restore point."},
}

// EngineDecision is the pane of an engine question: its title, its words and the parts of its answers. None of the answers is recommended: the engine does not know which is right.
func EngineDecision(what, why string, words []string, owner string) decision.Decision {
	d := decision.Decision{What: what, Why: why}
	for _, w := range words {
		o := engineParts[w]
		o.Label, o.Undo, o.CostRisk = w, strings.ReplaceAll(o.Undo, "{owner}", owner), strings.ReplaceAll(o.CostRisk, "{owner}", owner)
		d.Options = append(d.Options, o)
	}
	return d
}
