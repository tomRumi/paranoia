package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/store"
)

// transition does exactly one node transition (design 4.3). Errors roll the whole transaction back and count as an attempt.
func (e *eng) transition(ctx context.Context, tx Tx, c *card) error {
	if c.State == "ready" && e.restoreTick(tx, c) { // the owner chose to restore (the Restore button, or "restore" at a failed Live check): that call comes before anything the card was doing
		return nil
	}
	g := e.graphFor(ctx, tx, c.WFV)
	n := g.Node(c.Node)
	if n == nil {
		return fmt.Errorf("graph has no node %q", c.Node)
	}
	switch c.State { // a card with a run in flight is looked after at its node, whatever kind of node that is
	case "starting":
		e.launchTick(tx, c)
		return nil
	case "running":
		e.watch(tx, c, g, n)
		return nil
	case "waiting_children":
		return e.childrenTick(tx, c, g)
	case "waiting_research":
		e.researchTick(tx, c)
		return nil
	}
	switch n.Type {
	case graph.Trigger:
		to, _ := g.NextOf(n.ID)
		return e.enter(tx, c, g, to)
	case graph.Stage:
		return e.stageTick(tx, c, g, n)
	case graph.Agent:
		return e.agentTick(ctx, tx, c, g, n)
	case graph.Gate:
		return e.gateTick(ctx, tx, c, g, n)
	case graph.Condition:
		return e.conditionTick(tx, c, g, n)
	case graph.Connector:
		return e.connectorTick(tx, c, g, n)
	}
	return fmt.Errorf("node %s: type %q cannot be traversed", n.ID, n.Type)
}

// enter follows the graph to a node. (place, a hand move, Backlog and Done set the position themselves.) The node does its work on the next tick.
func (e *eng) enter(tx Tx, c *card, g *graph.Graph, to string) error {
	switch to {
	case graph.ToBlocked:
		e.block(tx, c, "OWNER", "The workflow sent this card to Blocked.")
		return nil
	case graph.ToBacklog:
		e.toBacklog(tx, c, "The workflow sent this card back to the backlog.")
		return nil
	}
	if g.Node(to) == nil {
		return fmt.Errorf("graph has no node %q", to)
	}
	gate := g.Node(to).Type == graph.Gate
	// The stage the card is in changes WITH its position, in the same write: a card that takes a back edge (a QA bug) is in Build from this commit on, not from the
	// next tick: a card Blocked on its way to Build rework must be Blocked in Build, because Blocked can only return to the stage it came from.
	tx.X(`UPDATE ao.cards SET engine_node=$2, stage_key=coalesce(NULLIF($4,''), stage_key), state='ready', state_detail='', due_at=now(), waiting_since=NULL, updated_at=now(), gate_seq=gate_seq+$3 WHERE id=$1`,
		c.ID, to, map[bool]int{true: 1}[gate], g.StageOf(to))
	c.Node, c.State = to, "ready"
	if st := g.StageOf(to); st != "" {
		c.Stage = st
	}
	if gate {
		c.GateSeq++
	}
	e.hist(tx, 0, "card", "card.enter", c, 0, "entered "+g.Node(to).Cfg.Name)
	return nil
}

func (e *eng) stageTick(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	st := n.Cfg
	if st.Kind == "done" {
		// ONE place for the rule (drift row 24, agreement 12): every road to Done ends here (a walk, a hand move, a last subtask), and a card is Done only when no Decision linked to
		// it is open AND it has acceptance criteria that have all passed (ao.card_criteria). Either keeps it AT the Done node with no WIP slot (it is past the work):
		//   - an open Decision: state ready, the reason in its chip; deciding it (decide, commands.go) makes it look again at once, DecisionRecheck is the fallback for one closed any other way;
		//   - criteria not passed, or none: an owner wait like a gate's (holdForGrades): waiting_gate with ONE Inbox item, no timer. The owner's grade or his Approve on the item makes it look again.
		var did int64
		var title string
		tx.Q1(`SELECT coalesce((array_agg(id ORDER BY id))[1],0), coalesce((array_agg(title ORDER BY id))[1],'') FROM ao.decisions WHERE card_id=$1 AND status='waiting'`, []any{c.ID}, &did, &title)
		var total int
		var open string
		tx.Q1(`SELECT count(*), coalesce(string_agg(id, ', ' ORDER BY ordinal) FILTER (WHERE passed IS NOT TRUE), '') FROM ao.card_criteria WHERE card=$1`, []any{c.ID}, &total, &open)
		if did != 0 || total == 0 || open != "" {
			if c.WipHeld {
				tx.X(`UPDATE ao.cards SET wip_held=false WHERE id=$1`, c.ID)
				c.WipHeld = false
				e.wakeWip(tx, c.Project)
			}
			if did == 0 {
				return e.holdForGrades(tx, c, n, st.Key, open)
			}
			tx.X(`UPDATE ao.cards SET stage_key=$2, state='ready', state_detail=$3, due_at=now()+$4::interval, waiting_since=coalesce(waiting_since, now()) WHERE id=$1`,
				c.ID, st.Key, fmt.Sprintf("Waiting for Decision D-%d before Done: %s", did, title), secs(e.cfg.DecisionRecheck))
			return nil
		}
		tx.X(`UPDATE ao.cards SET stage_key=$2, state='done', state_detail='Done', engine_node=$3, due_at=NULL, waiting_since=NULL, done_at=now(), wip_held=false, blocked_tag=NULL WHERE id=$1`, c.ID, st.Key, n.ID)
		c.Stage = st.Key
		e.hist(tx, 0, "card", "card.done", c, 0, "card reached "+st.Name)
		tx.After(e.sweepDone(c.UID)) // Done means what the card made is gone (owner rule 2026-11-23): its workspaces and run directories are cleared now
		if c.WipHeld {
			e.wakeWip(tx, c.Project)
		}
		e.wakeParent(tx, c)
		return nil
	}
	tx.X(`UPDATE ao.cards SET stage_key=$2 WHERE id=$1`, c.ID, st.Key)
	c.Stage = st.Key
	e.supersedeFrom(tx, c, g, n.ID)
	if st.WIP {
		if !e.takeWip(tx, c, st.Name) {
			return nil
		}
	} else if c.WipHeld {
		tx.X(`UPDATE ao.cards SET wip_held=false WHERE id=$1`, c.ID)
		c.WipHeld = false
		e.wakeWip(tx, c.Project)
	}
	to, _ := g.NextOf(n.ID)
	return e.enter(tx, c, g, to)
}

// takeWip takes the project's work-in-progress place for a card in a WIP stage; false means the card waits for one. A card that holds it keeps it.
func (e *eng) takeWip(tx Tx, c *card, stage string) bool {
	if c.WipHeld {
		return true
	}
	var limit int
	tx.Q1(`SELECT wip_limit FROM ao.projects WHERE id=$1 FOR UPDATE`, []any{c.Project}, &limit) // the lock makes the count safe
	var held int
	var holder string
	tx.Q1(`SELECT count(*), coalesce(min(p.prefix||'-'||x.no),'') FROM ao.cards x JOIN ao.projects p ON p.id=x.project_id WHERE x.project_id=$1 AND x.wip_held`, []any{c.Project}, &held, &holder)
	e.hook(tx.ctx, tx, "wip_counted", c) // after the count (as the name says, and as slots_counted does): a test holds a card here, with the number it read in hand
	ahead := aheadForWip(tx, c)
	if held+ahead >= limit {
		who := holder + " holds the only " + stage + " slot"
		if limit > 1 {
			who = fmt.Sprintf("all %d %s slots are held", limit, stage)
		}
		if held < limit {
			who = "a higher-priority card goes first for the " + stage + " slot"
		}
		e.wait(tx, c, "waiting_wip", "Waiting: "+who, 30*time.Second)
		return false
	}
	tx.X(`UPDATE ao.cards SET wip_held=true WHERE id=$1`, c.ID)
	c.WipHeld = true
	return true
}

// supersedeFrom voids the approvals of the gates on the way from a node to the end: the work they covered is going to be done again, so the old approvals must not stand for it.
// ONE rule for every way a card comes to a node that is not simply the next one: placed at a stage, moved there by hand, entering a stage, or sent back by a counted edge (back, loop)
// to any node, stage or not. (The first version voided by stage, and only when a stage was entered: a back edge to a node inside a stage left earlier approvals standing, and a hand
// move then passed on them.)
func (e *eng) supersedeFrom(tx Tx, c *card, g *graph.Graph, node string) {
	if gates := g.GatesFrom(node); len(gates) > 0 {
		tx.X(`UPDATE ao.decisions SET status='superseded' WHERE card_id=$1 AND kind='gate' AND status='decided' AND chosen='approve' AND gate_node_id = ANY($2)`, c.ID, gates)
	}
}

// wakeWip makes the cards waiting for a WIP place of the project look again now, and nudges every engine. It runs after the commit (Tx.Wake: the engine's lock order).
func (e *eng) wakeWip(tx Tx, project int64) {
	e.wakeCards(tx, `state='waiting_wip' AND project_id=$1`, project)
}

// wakeSlots does the same for the cards waiting for an agent slot.
func (e *eng) wakeSlots(tx Tx) { e.wakeCards(tx, `state='waiting_slot'`) }

// wakeCards makes the cards that match due now. The rows are locked in id order, so two wake-ups cannot wait for each other either.
func (e *eng) wakeCards(tx Tx, where string, args ...any) {
	tx.Wake(func(ctx context.Context) {
		e.pool.Exec(ctx, `UPDATE ao.cards SET due_at=now() WHERE id IN (SELECT id FROM ao.cards WHERE `+where+` ORDER BY id FOR UPDATE)`, args...)
		e.pool.Exec(ctx, `SELECT pg_notify('ao','')`)
	})
}

// toBacklog stops any run, releases WIP, parks the card idle. A card blocked in the Backlog was never placed, has no version and keeps the column it is in.
func (e *eng) toBacklog(tx Tx, c *card, why string) {
	e.endRunsOfCard(tx, c, "stopped", "", why)
	wipRel := "wip_held=false"
	if naive.On("plant_invariant") { // soak plant: a card sent back to Backlog keeps its WIP place
		wipRel = "wip_held=wip_held"
	}
	tx.Q1(`UPDATE ao.cards SET state='idle', state_detail='', engine_node=NULL, stage_key=coalesce((SELECT w.graph->'implicit'->'backlog'->>'key' FROM ao.workflow_versions w WHERE w.id=cards.workflow_version_id), stage_key),
		due_at=NULL, waiting_since=NULL, `+wipRel+`, attempts=0, claimed_until=NULL, last_error=NULL, blocked_tag=NULL, blocked_from_stage=NULL, restore_key=NULL, done_at=NULL WHERE id=$1
		RETURNING coalesce(stage_key,'')`, []any{c.ID}, &c.Stage)
	e.hist(tx, 0, "card", "card.backlog", c, 0, why)
	if c.WipHeld {
		e.wakeWip(tx, c.Project)
	}
}

// endRun ends one live run: the only writer of a run's ending (status, tag, reason, and the exit and result when a container exited). It frees the slot, wakes the
// cards waiting for one, and removes the container after the commit (G3).
func (e *eng) endRun(tx Tx, id int64, container, status, tag, reason string, st *contract.ContainerState) {
	var code, result, report any
	if st != nil {
		code, result, report = st.ExitCode, nilJSON(st.Result), nilJSON(st.Report)
	}
	// What the run did is the harness's own report (turns, tokens, why it stopped). It is a file the agent could write, so a value of the wrong type or size is not stored (store.ReportStatsSet), and the run ends all the same.
	tx.X(`UPDATE ao.runs SET status=$2, fail_tag=CASE WHEN $3 IN ('INFRA','AGENT') THEN $3 END, reason=$4, exit_code=$5, result=coalesce($6::jsonb, result),
		`+store.ReportStatsSet(7)+`,
		stop_reason=CASE WHEN $2='parked' AND $4='`+researchWait+`' THEN 'waiting_research' WHEN $2='parked' THEN 'waiting_owner' ELSE `+store.ReportStop(7)+` END, slot_pool=NULL, ended_at=now() WHERE id=$1 AND status IN ('starting','running')`, id, status, tag, reason, code, result, report)
	e.wakeSlots(tx)
	tx.After(func() { e.stopRemove(container) })
}

// endRunsOfCard ends every live run of the card the same way (cancel, a hand move, Backlog, Blocked).
func (e *eng) endRunsOfCard(tx Tx, c *card, status, tag, reason string) {
	rows, err := tx.Query(tx.ctx, `SELECT id, container_name FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running')`, c.ID)
	if err != nil {
		panic(err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		ID   int64
		Name string
	}])
	if err != nil {
		panic(err)
	}
	for _, r := range runs {
		e.endRun(tx, r.ID, r.Name, status, tag, reason, nil)
	}
}

// stopRemove stops and removes a container. Each call has the step bound (TxTimeout) of its own, the stop plus its grace: a hung podman holds this one
// goroutine for that long and nothing else; what it fails to remove the janitor removes.
func (e *eng) stopRemove(name string) {
	const grace = 5 * time.Second
	sctx, cancel := context.WithTimeout(context.Background(), e.cfg.TxTimeout+grace)
	e.d.Launcher.Stop(sctx, name, grace)
	cancel()
	rctx, cancel := context.WithTimeout(context.Background(), e.cfg.TxTimeout)
	e.d.Launcher.Remove(rctx, name)
	cancel()
}

// block parks the card in Blocked with the reason in words. A blocked card keeps its WIP place (design 4.7). The Inbox is not touched here besides the failure notice:
// the database closes the items about a card when it leaves its gate or Blocked (trigger card_inbox_in_step, migrations 0004 and 0005).
func (e *eng) block(tx Tx, c *card, tag, reason string) { e.blockCard(tx, c, tag, reason, true) }

// blockCard parks the card; failureNotice says whether a failure notice goes to the Inbox (a question that comes with its own item says it false).
func (e *eng) blockCard(tx Tx, c *card, tag, reason string, failureNotice bool) {
	e.endRunsOfCard(tx, c, "lost", tag, reason)
	tx.X(`UPDATE ao.cards SET state='blocked', state_detail=$2, blocked_tag=$3, blocked_fix=NULL, blocked_from_stage=stage_key, due_at=NULL, waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID, reason, tag)
	var n int
	tx.Q1(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.blocked'`, []any{c.ID}, &n)
	c.blockTag = tag
	e.hist(tx, 0, "card", "card.blocked", c, 0, reason)
	c.blockTag = ""
	if e.d.Notify != nil && failureNotice {
		e.d.Notify.Inbox(tx.ctx, tx.Tx, contract.InboxItem{Key: fmt.Sprintf("card:%s:p%d:%s:blocked:%d", c.UID, c.Placement, c.Node, n+1), Kind: "failure", Card: c.ID, From: contract.ActorID(e.sys),
			Title: c.key() + " is blocked: " + firstLine(reason), Sub: tag, Body: reason})
	}
	c.State = "blocked"
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 100 {
		s = cut.At(s, 100) + "..."
	}
	return s
}

// applyEdge follows an edge; a back or loop edge counts a round, and too many rounds need a person (design 4.4 step 7). With Review rounds empty (RoundsMax 0) there is no limit.
func (e *eng) applyEdge(tx Tx, c *card, g *graph.Graph, ed graph.Edge, why string) error {
	if ed.To == graph.ToBlocked && ed.Decision == "restore" { // the Live check failed after the publish (design 4.6, R14): restore or keep, the owner's call
		return e.askRestoreOrKeep(tx, c, ed.From, "The Live check failed after the publish: "+why+".")
	}
	if ed.Counted() {
		staleUnseen(tx, c.ID)
		e.supersedeFrom(tx, c, g, ed.To)
		k := ed.RoundKey()
		c.Rounds[k]++
		b, _ := json.Marshal(c.Rounds)
		tx.X(`UPDATE ao.cards SET rounds=$2 WHERE id=$1`, c.ID, b)
		if c.RoundsMax > 0 && c.Rounds[k] > c.RoundsMax {
			msg := fmt.Sprintf("The spec needs a person: %d rounds at %s, the project allows %d (Review rounds, on the project's Settings). %s", c.Rounds[k], k, c.RoundsMax, why)
			// A waiting engine Decision comes with a question in the Inbox that has its options as buttons (design 4.9), and no failure notice beside it: one question, one item.
			e.blockCard(tx, c, "OWNER", msg, false)
			// each rounds-exceeded is a question of its own: after "continue" the count restarts and can run out again (askOwner numbers them)
			return e.askOwner(tx, c, k, "rounds", "Rounds exceeded on "+c.key(), c.key()+": the spec needs a person", "Continue or stop", msg, []string{"continue", "stop"})
		}
	}
	return e.enter(tx, c, g, ed.To)
}

// askRestoreOrKeep blocks the card and files the one Decision "restore or keep" for a change that is on the target and is not good (design 4.6, R14): the Live check failed, or the
// publish itself left the target broken. node is the node the answer is routed from (decideOutside). Written once.
func (e *eng) askRestoreOrKeep(tx Tx, c *card, node, what string) error {
	msg := what + " The change is on the target; restore it to the point taken before the publish, or keep it."
	e.blockCard(tx, c, "OWNER", msg, false)
	return e.askOwner(tx, c, node, "livecheck", "Live check failed on "+c.key(), c.key()+": the Live check failed", "Restore or keep", msg, []string{"restore", "keep"})
}

// askOwner files a waiting engine Decision for a Blocked card and the Inbox item that carries its options as buttons (design 4.9, "Engine Decisions in the MVP"): one question,
// one item, no failure notice beside it (the caller blocks the card with blockCard(..., false)). Each ask of one node is a question of its own: the key counts them.
func (e *eng) askOwner(tx Tx, c *card, node, verb, title, itemTitle, sub, why string, options []string) error {
	if e.d.Notify == nil {
		return nil
	}
	opts, _ := json.Marshal(options)
	var asked int
	tx.Q1(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND gate_node_id=$2 AND placement=$3 AND idempotency_key LIKE $4`, []any{c.ID, node, c.Placement, "%:" + verb + ":q%"}, &asked)
	did, err := e.d.Notify.Decision(tx.ctx, tx.Tx, contract.DecisionRec{Key: fmt.Sprintf("card:%s:p%d:%s:g%d:%s:q%d", c.UID, c.Placement, node, c.totalRounds(), verb, asked+1), Kind: "engine", Title: title,
		Why: why, Status: "waiting", Project: c.Project, Card: c.ID, RaisedBy: contract.ActorID(e.sys), GateNode: node, Placement: c.Placement, Round: c.totalRounds(), Options: opts})
	if err != nil {
		return err
	}
	_, err = e.d.Notify.Inbox(tx.ctx, tx.Tx, contract.InboxItem{Key: fmt.Sprintf("decision:%d", did), Kind: "decision", Card: c.ID, From: contract.ActorID(e.sys), GateNode: node, DecisionID: did,
		Title: itemTitle, Sub: sub, Body: why, Options: opts})
	return err
}

// ---- gates -------------------------------------------------------------------------------------------------

func (e *eng) gateTick(ctx context.Context, tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	gc := n.Cfg
	// design 4.4 step 1: the restore point a gate asks for is taken now, before the owner is asked, so he sees it as evidence
	if gc.Gate != "none" && c.Connector != nil && gateNeedsRestorePoint(n) && !e.ensureRestorePoint(tx, c, c.restoreKey(n.ID)+fmt.Sprintf(":g%d:v%d", c.totalRounds(), c.GateSeq), "gate "+gc.Name) {
		return nil
	}
	var used verdict // the run an agent gate consumes judges the reviewer's own entries; a gate with a review run of its own has none yet
	if gc.Gate == "agent" && gc.Consumes != "" {
		used = e.lastVerdict(tx, c, gc.Consumes)
	}
	if missing := e.evidenceMissing(ctx, tx, c, n, used.run); len(missing) > 0 {
		be, ok := g.EdgeOf(n.ID, graph.Back)
		if !ok {
			e.block(tx, c, "AGENT", "Evidence missing at gate "+gc.Name+": "+strings.Join(missing, "; ")+". The gate has no back edge.")
			return nil
		}
		e.hist(tx, 0, "gate", "gate.evidence_missing", c, 0, "sent back, evidence missing: "+strings.Join(missing, "; "))
		return e.applyEdge(tx, c, g, be, "Evidence missing: "+strings.Join(missing, "; "))
	}
	switch gc.Gate {
	case "none":
		return e.approve(tx, c, g, n, contract.ActorID(e.sys), "no gate required", 0)
	case "agent":
		if gc.Consumes != "" {
			if !used.ok {
				e.block(tx, c, "AGENT", fmt.Sprintf("Gate %q uses the result of %s, which has none in this placement.", gc.Name, gc.Consumes))
				return nil
			}
			return e.agentVerdict(ctx, tx, c, g, n, used)
		}
		return e.startRun(ctx, tx, c, g, n, runPlan{kind: "gate_review", agent: gc.Approver, mode: "ro"})
	default: // owner
		return e.ownerGate(tx, c, g, n)
	}
}

// evidenceMissing is what the gate's required evidence still lacks for this card and approver run (nothing when no checker is wired or the gate asks for none).
func (e *eng) evidenceMissing(ctx context.Context, tx Tx, c *card, n *graph.Node, approver int64) []string {
	if n.Cfg.Gate == "none" || e.d.Evidence == nil {
		return nil
	}
	missing, err := e.d.Evidence.Check(ctx, tx.Tx, c.ID, n, approver)
	if err != nil {
		panic(err)
	}
	return missing
}

// verdict is the typed result of a finished run: what it said, the words, and the run that said it (ok is false when there is none).
type verdict struct {
	v, summary string
	run        int64
	ok         bool
}

// askForEvidence asks the reviewer ONCE to do what it skipped (design 4.4, finding 8 of the slice-3 review; the same single nudge a run with no result gets, and the same budget: one for the series
// of runs of this placement, node and round). The reviewer is woken in its own session with the words of what is missing; it returns false when the request was already made, and the approval is
// then refused. The node woken is the one whose run is being judged: the gate's own review run, or the node the gate consumes.
func (e *eng) askForEvidence(tx Tx, c *card, g *graph.Graph, n *graph.Node, r verdict, missing []string) bool {
	var key string
	tx.Q1(`SELECT run_key FROM ao.runs WHERE id=$1`, []any{r.run}, &key)
	if key == "" || !e.nudgeLeft(tx, c, key) {
		return false
	}
	text := "You approved, but your own work does not show the evidence the gate asks for: " + strings.Join(missing, "; ") + ". Do those checks yourself with your tools, then submit your verdict again."
	e.histNudge(tx, c, r.run, "approved without the evidence the gate asks for, asking once", text)
	node := n.ID
	if n.Cfg.Gate == "agent" && n.Cfg.Consumes != "" {
		node = n.Cfg.Consumes
	}
	if node != n.ID {
		if err := e.enter(tx, c, g, node); err != nil {
			panic(err)
		}
		return true
	}
	tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now()+interval '2 seconds' WHERE id=$1`, c.ID)
	return true
}

// agentVerdict acts on an agent gate's verdict. An approval counts only if the evidence the reviewer owes holds in ITS OWN run, judged now, after the verdict (design 4.4 "Real-review
// rule"): a reviewer that approved without looking is refused, visibly (the Decision says refused_no_evidence), and the card is Blocked for a person to Re-run the review.
func (e *eng) agentVerdict(ctx context.Context, tx Tx, c *card, g *graph.Graph, n *graph.Node, r verdict) error {
	switch r.v {
	case "approve", "pass":
		if e.didTheWork(tx, c, r.run) {
			why := fmt.Sprintf("Gate %q: the approval came from an agent that did read-write work on this card in this placement. An agent does not mark its own work. Press Re-run to have it reviewed by another.", n.Cfg.Name)
			if err := e.recordGate(tx, c, n, 0, r.run, "refused_self_approval", "rejected", why, "gate.refused_self_approval", why); err != nil {
				return err
			}
			e.block(tx, c, "AGENT", why)
			return nil
		}
		if missing := e.evidenceMissing(ctx, tx, c, n, r.run); len(missing) > 0 {
			if e.askForEvidence(tx, c, g, n, r, missing) {
				return nil
			}
			why := fmt.Sprintf("Gate %q: the reviewer approved, but its own run lacks the evidence the gate asks for (it was asked once to do the checks): %s. Press Re-run to have the work reviewed again.", n.Cfg.Name, strings.Join(missing, "; "))
			if err := e.recordGate(tx, c, n, 0, r.run, "refused_no_evidence", "rejected", why, "gate.refused_no_evidence", why); err != nil {
				return err
			}
			e.block(tx, c, "AGENT", why)
			return nil
		}
		e.noteJudged(tx, c, g, cmp.Or(n.Cfg.Consumes, n.ID))
		return e.approve(tx, c, g, n, 0, r.summary, r.run)
	case "send_back", "bug", "fail":
		return e.doSendBack(tx, c, g, n, 0, r.summary, r.run)
	case "escalate":
		return e.ownerGate(tx, c, g, n)
	}
	e.block(tx, c, "AGENT", fmt.Sprintf("Gate %q got the verdict %q, which is not approve, send_back or escalate.", n.Cfg.Name, r.v))
	return nil
}

// holdForGrades is the wait in front of Done for the acceptance criteria (fn-must M2): the owner grades the rows open (or adds rows to a card that has none). It is an owner wait like a gate's:
// state waiting_gate at the Done node, ONE Inbox item that names the rows, no timer. A new visit (gate_seq) per wait, so each wait has an item of its own (the trigger closes the last one when
// the card leaves). The owner's Approve on the item, or his grade on the card page (which sends that Approve), makes the card look again (gateAnswer): Done when every row has passed, else a new wait.
func (e *eng) holdForGrades(tx Tx, c *card, n *graph.Node, stage, open string) error {
	what := "grade " + open
	if open == "" {
		what = "add acceptance criteria to"
	}
	tx.X(`UPDATE ao.cards SET stage_key=$2, state='waiting_gate', state_detail=$3, due_at=NULL, waiting_since=coalesce(waiting_since, now()), gate_seq=gate_seq+1 WHERE id=$1`,
		c.ID, stage, "Waiting for you: "+what)
	c.Stage, c.State = stage, "waiting_gate"
	c.GateSeq++
	if e.d.Notify != nil {
		if _, err := e.d.Notify.Inbox(tx.ctx, tx.Tx, contract.InboxItem{Key: "gate:" + c.gateKey(n.ID), Kind: "approval", Card: c.ID, GateNode: n.ID, From: contract.ActorID(e.sys),
			Title: what + " on " + c.key(), Sub: "Grade the acceptance criteria on the card page; the card is Done when every one has passed", Body: c.Title}); err != nil {
			return err
		}
	}
	e.hist(tx, 0, "gate", "gate.waiting", c, 0, "waiting for the owner before Done: "+what)
	return nil
}

func (e *eng) ownerGate(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	if naive.On("skipgate") { // A10: the engine passes an owner gate itself (the invariants alone must see it: ci/engine/breakfix.sh)
		return e.approve(tx, c, g, n, 0, "skipped by the break", 0)
	}
	if e.d.Notify != nil {
		opts, run := e.gateDecision(tx, c, g, n)
		from := contract.ActorID(e.sys)
		if run != 0 { // the agent whose run handed the decision in is who asks (an agent's id is its actor's)
			tx.Q1(`SELECT agent_id FROM ao.runs WHERE id=$1`, []any{run}, &from)
		}
		if _, err := e.d.Notify.Inbox(tx.ctx, tx.Tx, contract.InboxItem{Key: "gate:" + c.gateKey(n.ID), Kind: "approval", Card: c.ID, GateNode: n.ID, From: from, Options: opts, Run: run,
			Title: c.key() + ": " + n.Cfg.Name, Sub: "Waiting for your approval", Body: c.Title}); err != nil {
			return err
		}
	}
	tx.X(`UPDATE ao.cards SET state='waiting_gate', state_detail=$2, waiting_since=now(), due_at=NULL WHERE id=$1`, c.ID, "Waiting for you: "+n.Cfg.Name)
	e.hist(tx, 0, "gate", "gate.waiting", c, 0, "waiting for the owner at "+n.Cfg.Name)
	return nil
}

// recordGate writes what a gate outcome is (agreement 12, design 4.4): one Decision row, the owner's request for it resolved with the answer, one history row. run is the reviewer's
// run for an agent gate, 0 for a person or a gate that asks for nothing; by 0 is the engine.
func (e *eng) recordGate(tx Tx, c *card, n *graph.Node, by contract.ActorID, run int64, chosen, status, why, action, summary string) error {
	if by == 0 {
		by = contract.ActorID(e.sys)
	}
	if e.d.Notify != nil {
		var offered []byte // what the person was asked: the open request's decision
		tx.Q1(`SELECT coalesce((SELECT options FROM ao.inbox_items WHERE idempotency_key=$1), '[]')`, []any{"gate:" + c.gateKey(n.ID)}, &offered)
		if _, err := e.d.Notify.Decision(tx.ctx, tx.Tx, contract.DecisionRec{Options: offered, Key: c.gateKey(n.ID) + ":" + chosen, Kind: "gate", Title: n.Cfg.Name + " on " + c.key(), Why: why, Chosen: chosen,
			Status: status, Project: c.Project, Card: c.ID, Run: run, RaisedBy: contract.ActorID(e.sys), DecidedBy: by, GateNode: n.ID, Placement: c.Placement, Round: c.totalRounds()}); err != nil {
			return err
		}
		e.d.Notify.ResolveInbox(tx.ctx, tx.Tx, "gate:"+c.gateKey(n.ID), chosen)
	}
	e.hist(tx, by, "gate", action, c, run, summary)
	return nil
}

// approve: the gate is passed (4.4 step 6): the Decision, then the next node.
func (e *eng) approve(tx Tx, c *card, g *graph.Graph, n *graph.Node, by contract.ActorID, why string, run int64) error {
	summary := "approved " + n.Cfg.Name
	if by != 0 && why != "" { // a person's choice and note are part of what happened to the card
		summary += ": " + why
	}
	if err := e.recordGate(tx, c, n, by, run, "approve", "decided", why, "gate.approved", summary); err != nil {
		return err
	}
	to, ok := g.NextOf(n.ID)
	if !ok {
		return fmt.Errorf("gate %s has no next edge", n.ID)
	}
	if e.holdForChildren(tx, c, g, n, to) {
		return nil
	}
	return e.enter(tx, c, g, to)
}

// doSendBack: the work goes back along the gate's back edge (4.4 step 7), with the reason as the next wake's message and a round counted.
func (e *eng) doSendBack(tx Tx, c *card, g *graph.Graph, n *graph.Node, by contract.ActorID, reason string, run int64) error {
	be, ok := g.EdgeOf(n.ID, graph.Back)
	if !ok {
		e.block(tx, c, "AGENT", "Gate "+n.Cfg.Name+" sent the work back, and the workflow has no back edge there.")
		return nil
	}
	if err := e.recordGate(tx, c, n, by, run, "send_back", "rejected", reason, "gate.sent_back", "sent back from "+n.Cfg.Name+": "+reason); err != nil {
		return err
	}
	return e.applyEdge(tx, c, g, be, reason)
}

// didTheWork says whether the agent of this (approving) run also had a run in read-write mode on this card in this placement: Validate refuses a graph whose approver writes in the gate's own stage
// (R13); this is the same rule on the data, for a pinned graph or a hand-moved card that got past it.
func (e *eng) didTheWork(tx Tx, c *card, run int64) bool {
	var n int
	tx.Q1(`SELECT count(*) FROM ao.runs w WHERE w.card_id=$1 AND w.mode='rw' AND w.run_key LIKE $2 AND w.agent_id=(SELECT agent_id FROM ao.runs WHERE id=$3)`, []any{c.ID, fmt.Sprintf("card:%s:p%d:%%", c.UID, c.Placement), run}, &n)
	return n > 0
}

// lastVerdict reads the verdict of the latest finished run of a node in this placement.
func (e *eng) lastVerdict(tx Tx, c *card, node string) verdict {
	var id int64
	var v, s *string
	err := tx.QueryRow(tx.ctx, `SELECT id, result->>'verdict', result->>'summary' FROM ao.runs WHERE card_id=$1 AND status='ok' AND run_key LIKE $2 ORDER BY id DESC LIMIT 1`,
		c.ID, fmt.Sprintf("card:%s:p%d:%s:%%", c.UID, c.Placement, node)).Scan(&id, &v, &s)
	if err == pgx.ErrNoRows || v == nil {
		return verdict{}
	}
	if err != nil {
		panic(err)
	}
	r := verdict{v: *v, run: id, ok: true}
	if s != nil {
		r.summary = *s
	}
	return r
}

func (e *eng) conditionTick(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	if pn, live := publishBefore(g, n); pn != nil { // this Live check was started because the publish state was unknown: the owner is asked with what it saw, nothing is routed
		var st string
		if tx.QueryRow(tx.ctx, `SELECT status FROM ao.effects WHERE key=$1`, e.publishKey(tx, c, pn)).Scan(&st) == nil && st == "unknown" {
			return e.unknownAfterLiveCheck(tx, c, g, pn, live)
		}
	}
	var v *string
	err := tx.QueryRow(tx.ctx, `SELECT result->>$2 FROM ao.runs WHERE card_id=$1 AND status='ok' AND result IS NOT NULL ORDER BY id DESC LIMIT 1`, c.ID, n.Cfg.On).Scan(&v)
	if err != nil && err != pgx.ErrNoRows {
		panic(err)
	}
	if v == nil {
		e.block(tx, c, "AGENT", fmt.Sprintf("No route at %q: the last result has no %q.", n.Cfg.Name, n.Cfg.On))
		return nil
	}
	ed, ok := g.EdgeOf(n.ID, *v)
	if !ok {
		e.block(tx, c, "AGENT", fmt.Sprintf("No route at %q: the result %q is not one of %v.", n.Cfg.Name, *v, n.Cfg.Values))
		return nil
	}
	e.hist(tx, 0, "card", "card.routed", c, 0, fmt.Sprintf("%s: %s", n.Cfg.Name, *v))
	why := fmt.Sprintf("%s reported %s", n.Cfg.Name, *v)
	e.noteRouted(tx, c, g, n.ID, ed)
	return e.applyEdge(tx, c, g, ed, why)
}
