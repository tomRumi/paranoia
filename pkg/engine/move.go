package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

func (e *eng) Place(ctx context.Context, ptx pgx.Tx, card int64, stage string, by contract.ActorID) error {
	var post after
	tx := Tx{ptx, ctx, &post}
	return guard(func() error {
		m, err := e.manifestFor(ctx, tx, card) // an outside call: asked before the row is locked
		if err != nil {
			return err
		}
		tx.X(`SELECT id FROM ao.cards WHERE id=$1 FOR UPDATE`, card)
		c := e.loadCard(tx, card)
		if c.State != "idle" {
			return contract.Refuse(409, "%s is %s; only a card in Backlog can be placed", c.key(), c.State)
		}
		if err := refuseClosed(tx, c); err != nil {
			return err
		}
		return e.place(tx, c, stage, by, m)
	})
}

// refuseClosed: a closed card (Backlog list "closed") is not moved or placed until it is reopened.
func refuseClosed(tx Tx, c *card) error {
	var closed bool
	tx.Q1(`SELECT backlog_list='closed' FROM ao.cards WHERE id=$1`, []any{c.ID}, &closed)
	if closed {
		return contract.Refuse(409, "%s is closed. Reopen it first.", c.key())
	}
	return nil
}

func (e *eng) currentVersion(tx Tx, project int64) (int64, *graph.Graph) {
	var v int64
	err := tx.QueryRow(tx.ctx, `SELECT coalesce(w.current_version_id,0) FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=$1`, project).Scan(&v)
	if err != nil || v == 0 {
		panic(contract.Refuse(409, "the project's workflow has no saved version"))
	}
	return v, e.graphFor(tx.ctx, tx, v)
}

// place pins the current workflow version, counts the placement up and puts the card at the entry of a work stage (design 4.9).
func (e *eng) place(tx Tx, c *card, stage string, by contract.ActorID, m *manifestOut) error {
	v, full := e.currentVersion(tx, c.Project)
	off := full.LeftOut(graph.ParseChoice(c.Choice))
	if why := full.ChoiceProblem(off); why != "" { // the workflow may have changed since the choice was made
		return contract.Refuse(409, "%s cannot start with its choice of who works on it: %s. Choose again (Who works on this card).", c.key(), why)
	}
	g := e.reducedFor(tx.ctx, tx, v, c.Choice)
	if !g.Placeable(stage) {
		return contract.Refuse(409, "%q is not a stage a card can be placed in", stage)
	}
	si, _ := g.StageByKey(stage)
	var criteria int
	tx.Q1(`SELECT count(*) FROM ao.card_criteria WHERE card=$1`, []any{c.ID}, &criteria)
	if criteria == 0 { // a card with no acceptance criteria could never be graded, nor reach Done: said here, where the owner can fix it
		return contract.Refuse(409, "%s has no acceptance criteria. Add at least one on the card page (Acceptance criteria), then move it again: a card is Done only when every criterion has passed.", c.key())
	}
	// A card in Backlog has left no stage, so no exit gate stands in its way: Backlog to Build or to QA is allowed wherever the matrix has it (design 4.9 move rows, the
	// matrix of Appendix A). The card still has to pass the gates of the stages it works in to reach Done (ci/engine/invariants: gate-needs-approval).
	// binding (design 4.2): the project must be able to run its workflow, said now and in words
	var mcpRaw, targetsRaw []byte
	proj := graph.Project{HasConnector: c.Connector != nil}
	if c.Connector != nil { // the connector says which verbs it offers: binding asks it (design 4.2, 4.6), it is not guessed
		if m == nil {
			return contract.Refuse(409, "%s changed while the connector was asked about it; try again", c.key())
		}
		proj.ConnectorVerbs, proj.PublishIsNoop = m.Verbs, m.PublishIsNoop
	}
	tx.Q1(`SELECT `+store.ProjectSlotsSQL+`, `+store.ProjectHasEnvSQL+`, `+store.ProjectTargetsSQL+` FROM ao.projects p WHERE p.id=$1`, []any{c.Project}, &mcpRaw, &proj.HasEnv, &targetsRaw)
	proj.Targets = graph.ParseBindTargets(targetsRaw)
	proj.ServerSlots = environment.AnsweredBy(mcpRaw, len(proj.Targets))
	if errs := graph.Bind(g, proj); len(errs) > 0 {
		return contract.Refuse(409, "%s cannot run the workflow in this project: %s", c.key(), strings.Join(errs, "; "))
	}
	e.setPlacement(tx, c.ID, v, si.Node, si.Key)
	c.Stage, c.Node, c.WFV = si.Key, si.Node, v
	c.Placement++
	e.supersedeFrom(tx, c, g, si.Node)
	e.hist(tx, by, "card", "card.placed", c, 0, "placed in "+si.Name)
	e.histLeftOut(tx, c, full, off)
	notify(tx)
	return nil
}

// histLeftOut writes one line per step this placement runs without, with the reason its choice gave.
func (e *eng) histLeftOut(tx Tx, c *card, full *graph.Graph, off []string) {
	ch := graph.ParseChoice(c.Choice)
	for _, id := range off {
		n := full.Node(id)
		e.hist(tx, 0, "gate", "step.skipped", c, 0, n.Cfg.Name+" ("+n.Cfg.Agent+"): not run, left out for this card: "+ch.Reason)
	}
}

// setPlacement is the ONE write that puts a card at a stage's node: a new placement of a clean card. A command places a card (place); a parent places its subtasks (holdForChildren).
func (e *eng) setPlacement(tx Tx, card, wfv int64, node, stage string) {
	tx.X(`UPDATE ao.cards SET workflow_version_id=$2, placement_seq=placement_seq+1, state='ready', state_detail='Starting', engine_node=$3, stage_key=$4, rounds='{}', attempts=0,
		claimed_until=NULL, last_error=NULL, wip_held=false, waiting_since=NULL, due_at=now(), blocked_tag=NULL, blocked_from_stage=NULL, restore_key=NULL, updated_at=now() WHERE id=$1`, card, wfv, node, stage)
}

// move: who may move a card between stages by hand (design 4.4, 4.9). Two rules sit on top of the workflow's moves table, and no table can switch them off:
//   - Blocked is not a place a card can leave from anywhere: a blocked card goes back to the stage it was blocked in, or to the Backlog.
//   - Gates still apply. A move forward needs every gate of the stages it leaves behind to be passed NOW (an approval is voided when the card re-enters the stage).
//
// A blocked card is judged by the stage it was blocked in, so Blocked is never a way around a gate.
func (e *eng) move(tx Tx, c *card, cmd contract.Command, manifest *manifestOut) (string, error) {
	if err := refuseClosed(tx, c); err != nil {
		return "", err
	}
	wfv, g := c.WFV, (*graph.Graph)(nil)
	if wfv == 0 || c.State == "idle" {
		_, g = e.currentVersion(tx, c.Project)
	} else {
		g = e.cardGraph(tx.ctx, tx, c)
	}
	backlog, blocked := g.Implicit["backlog"].Key, g.Implicit["blocked"].Key
	from, gateFrom := c.Stage, c.Stage // from: the column the moves table talks about; gateFrom: the stage whose gates the card has to have passed
	switch c.State {
	case "idle":
		from, gateFrom = backlog, backlog
	case "blocked":
		from, gateFrom = blocked, c.BlockedIn
	}
	to, prevState, prevPlacement := cmd.ToStage, c.State, c.Placement
	toInfo, known := g.StageByKey(to)
	if why := delegatedRefusal(tx, c, cmd); why != "" {
		return "", contract.Refuse(409, "%s", why)
	}
	rec := func(toKey, summary string) { // the history row of this move: before, after, who, which role
		e.histMove(tx, cmd, &card{ID: c.ID, Project: c.Project, State: prevState}, wfv, prevPlacement, from, gateFrom, toKey, withReason(g, cmd, toKey, summary))
	}
	if from == to {
		return "", contract.Refuse(409, "%s is already in %s", c.key(), name(g, to))
	}
	if !known {
		return "", contract.Refuse(409, "there is no stage %q", to)
	}
	if c.State == "blocked" && e.twoStepsBack(tx, c, g, cmd, gateFrom, to) {
		first := cmd
		first.ToStage = gateFrom
		if _, err := e.move(tx, c, first, manifest); err != nil {
			return "", err
		}
		return e.move(tx, e.loadCard(tx, c.ID), cmd, manifest)
	}
	if why := e.mayMove(tx, c, g, cmd, from, to); why != "" {
		return "", contract.Refuse(409, "%s", why)
	}
	if err := onlyBack(c, g, gateFrom, to); err != nil {
		return "", err
	}
	if why := e.passRefusal(tx, c, g, cmd, gateFrom, toInfo); why != "" {
		return "", contract.Refuse(409, "%s", why)
	}
	switch {
	case to == g.Implicit["backlog"].Key:
		e.toBacklog(tx, c, "moved to the backlog")
		rec(to, fmt.Sprintf("moved %s to the backlog", from))
		return "moved to " + name(g, to), nil
	case to == g.Implicit["blocked"].Key:
		if cmd.Reason == "" {
			return "", contract.ErrBlockedNeedsReason
		}
		e.endRunsOfCard(tx, c, "stopped", "", "Moved to Blocked: "+cmd.Reason)
		e.block(tx, c, "OWNER", "Moved to Blocked: "+cmd.Reason)
		rec(to, "moved to Blocked: "+cmd.Reason)
		return "moved to Blocked", nil
	}
	if c.State == "idle" || c.WFV == 0 {
		if err := e.place(tx, c, to, cmd.By, manifest); err != nil {
			return "", err
		}
		rec(to, fmt.Sprintf("moved %s to %s", name(g, from), name(g, to)))
		return "placed in " + name(g, to), nil
	}
	// a jump inside the workflow: stop any run, go to the entry of the stage
	e.endRunsOfCard(tx, c, "stopped", "", "card moved by hand")
	staleUnseen(tx, c.ID)
	e.supersedeFrom(tx, c, g, toInfo.Node)
	tx.X(`UPDATE ao.cards SET engine_node=$2, state='ready', state_detail='', stage_key=$3, due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL, blocked_tag=NULL, blocked_from_stage=NULL, restore_key=NULL, updated_at=now() WHERE id=$1`, c.ID, toInfo.Node, toInfo.Key)
	rec(to, fmt.Sprintf("moved %s to %s", name(g, gateFromOr(from, gateFrom)), name(g, to)))
	return "moved to " + name(g, to), nil
}

// firstUnpassedGate is the one rule behind every move that goes forward. It returns the first gate (in stage order) that lies on the way from the stage `from` up to,
// not including, the stage `to` and has no current approval, or nil. A current approval is a Decision approve for this card's placement that was not superseded (none counts for a card
// in the Backlog: placing it starts a new placement). every: the gates between count too, not only those of the stage that is left.
func (e *eng) firstUnpassedGate(tx Tx, c *card, g *graph.Graph, from, to string, every bool) *graph.Node {
	stages := g.Stages()
	idx := func(k string) int {
		for i, s := range stages {
			if s.Key == k {
				return i
			}
		}
		return -1
	}
	fi, ti := idx(from), idx(to)
	if fi < 0 || ti <= fi {
		return nil
	}
	if si, _ := g.StageByKey(to); si.Kind != "done" && ti > fi+1 && !every {
		ti = fi + 1 // a move to a work stage needs the EXIT gates of the stage it leaves; only a move to Done needs every gate on the way (design 4.9)
	}
	var first *graph.Node
	firstAt := len(stages)
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Type != graph.Gate || n.Cfg.Gate == "none" {
			continue
		}
		gi := idx(g.StageOf(n.ID))
		if gi < fi || gi >= ti || gi >= firstAt {
			continue
		}
		var passed bool
		if c.State != "idle" {
			tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND gate_node_id=$2 AND placement=$3 AND chosen='approve' AND status='decided')`, []any{c.ID, n.ID, c.Placement}, &passed)
		}
		if !passed {
			first, firstAt = n, gi
		}
	}
	return first
}

// gateFromOr names where a card was for the history: the stage a blocked card was blocked in, else the column it was in.
func gateFromOr(from, gateFrom string) string {
	if gateFrom != "" {
		return gateFrom
	}
	return from
}

func name(g *graph.Graph, key string) string {
	if s, ok := g.StageByKey(key); ok {
		return s.Name
	}
	return key
}

// A Blocked card goes back to where it stopped, or to the Backlog.
func onlyBack(c *card, g *graph.Graph, gateFrom, to string) error {
	backlog := g.Implicit["backlog"].Key
	if c.State != "blocked" || to == backlog || to == gateFrom {
		return nil
	}
	back := "the Backlog"
	if gateFrom != "" && gateFrom != backlog {
		back = name(g, gateFrom) + " or the Backlog"
	}
	return contract.Refuse(409, "%s is Blocked in %s. It can only go back to %s, not to %s.", c.key(), name(g, gateFrom), back, name(g, to))
}
