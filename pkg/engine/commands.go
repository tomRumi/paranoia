package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/graph"
)

// Apply runs one command in its own transaction and commits it (also when the refusal was recorded as dropped),
// then runs the work that must follow the commit (stopping and removing containers: G3).
func Apply(ctx context.Context, en Engine, pool beginner, c contract.Command) (contract.Result, error) {
	e, ok := en.(*eng)
	if !ok {
		return contract.Result{}, fmt.Errorf("Apply needs the tick engine")
	}
	return e.apply(ctx, pool, c)
}

// beginner is what the caller of Apply opens a transaction with (a pool, a connection).
type beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

func (e *eng) apply(ctx context.Context, pool beginner, cmd contract.Command) (res contract.Result, err error) {
	for try := 0; try < 3; try++ { // a transaction the database undid (a deadlock with another writer) changed nothing: the command, which is idempotent, is applied again
		if res, err = e.applyOnce(ctx, pool, cmd); !infra(err) || ctx.Err() != nil {
			break
		}
	}
	return res, err
}

func (e *eng) applyOnce(ctx context.Context, pool beginner, cmd contract.Command) (contract.Result, error) {
	ptx, err := pool.Begin(ctx)
	if err != nil {
		return contract.Result{}, err
	}
	defer ptx.Rollback(context.Background())
	var post after
	res, cerr := e.runCommand(ctx, Tx{ptx, ctx, &post}, cmd)
	if cerr != nil && !res.Recorded {
		return res, cerr
	}
	if err := ptx.Commit(ctx); err != nil {
		return contract.Result{}, err
	}
	e.afterCommit(&post) // the podman calls are off the request: a podman stop that hangs must not hold the person who pressed the button
	return res, cerr
}

// Command is the interface form (design 4.10): the caller owns the transaction. Work that follows the commit is left to the
// janitor, which runs 3 s later and then every 30 s.
func (e *eng) Command(ctx context.Context, ptx pgx.Tx, cmd contract.Command) (contract.Result, error) {
	var post after
	res, err := e.runCommand(ctx, Tx{ptx, ctx, &post}, cmd)
	if len(post.removals) > 0 {
		time.AfterFunc(3*time.Second, e.janitorOnce)
	}
	return res, err // the caller commits: the wake-ups it registered are not run (the cards they would wake look again at their own due time)
}

// runCommand applies one command; a panic (a database error, or a Refusal raised deep inside) comes back as its error.
func (e *eng) runCommand(ctx context.Context, tx Tx, cmd contract.Command) (res contract.Result, err error) {
	err = guard(func() (gerr error) { res, gerr = e.command(ctx, tx, cmd); return })
	return res, err
}

func (e *eng) command(ctx context.Context, tx Tx, cmd contract.Command) (res contract.Result, err error) {
	var manifest *manifestOut
	if cmd.Kind == "move" || startsProposed(ctx, tx, cmd) { // a move out of Backlog places the card, and placing asks the connector: an outside call, so before the row is locked
		if manifest, err = e.manifestFor(ctx, tx, cmd.Card); err != nil {
			return res, err
		}
	}
	// G6: a decision locks the card row first, so a decision and the gate timeout can never both win
	var lockedID int64
	if e := tx.QueryRow(ctx, `SELECT id FROM ao.cards WHERE id=$1 FOR UPDATE`, cmd.Card).Scan(&lockedID); e == pgx.ErrNoRows {
		return res, contract.Refuse(404, "no such card")
	} else if e != nil {
		return res, e
	}
	if err := roleAllows(cmd); err != nil {
		return res, err
	}
	var status, drop string
	if e := tx.QueryRow(ctx, `SELECT status, coalesce(drop_reason,'') FROM ao.commands WHERE id=$1`, cmd.ID).Scan(&status, &drop); e == nil {
		if status == "dropped" {
			return contract.Result{Duplicate: true, Message: drop}, contract.Refuse(409, "%s", drop)
		}
		return contract.Result{Duplicate: true, Message: "duplicate command ignored (already applied)"}, nil
	} else if e != pgx.ErrNoRows {
		return res, e
	}
	c := e.loadCard(tx, cmd.Card)
	c.cmd, c.role = cmd.ID, cmd.Role
	e.hook(ctx, tx, "command_loaded", c)
	drop2 := func(text string) (contract.Result, error) {
		tx.X(`INSERT INTO ao.commands(id,card_id,placement,kind,node_id,round,payload,actor_id,status,drop_reason) VALUES ($1,$2,$3,$4,$5,$6,'{}',$7,'dropped',$8)`,
			cmd.ID, c.ID, c.Placement, cmd.Kind, cmd.Node, cmd.Round, int64(cmd.By), text)
		return contract.Result{Recorded: true, Message: text}, contract.Refuse(409, "%s", text)
	}
	applied := func(msg string) (contract.Result, error) {
		payload, _ := json.Marshal(map[string]string{"reason": cmd.Reason, "to": cmd.ToStage, "option": cmd.Option})
		tx.X(`INSERT INTO ao.commands(id,card_id,placement,kind,node_id,round,payload,actor_id,status) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'applied')`,
			cmd.ID, c.ID, c.Placement, cmd.Kind, cmd.Node, cmd.Round, payload, int64(cmd.By))
		notify(tx)
		return contract.Result{Applied: true, Message: msg}, nil
	}
	if cmd.Role == deputyRole {
		if why := e.deputyRefusal(tx, c, cmd); why != "" {
			return drop2(why)
		}
	}
	switch cmd.Kind {
	case "approve", "send_back":
		return e.gateAnswer(ctx, tx, c, cmd, drop2, applied)
	case "move":
		msg, rerr := e.move(tx, c, cmd, manifest)
		if rerr != nil {
			if rf, ok := rerr.(contract.Refusal); ok && rf.Code == 409 {
				return drop2(rf.Text)
			}
			return res, rerr
		}
		return applied(msg)
	case "cancel":
		if !e.cancelRun(tx, c, cmd) {
			return drop2(fmt.Sprintf("%s has no run in progress to cancel.", c.key()))
		}
		return applied("cancelled")
	case "decide":
		return e.decide(ctx, tx, c, cmd, manifest, drop2, applied)
	case "rerun":
		return e.rerun(ctx, tx, c, cmd, drop2, applied)
	case "restore":
		return e.restore(tx, c, cmd, drop2, applied)
	case "publish_unreviewed":
		return e.publishUnreviewed(ctx, tx, c, cmd, drop2, applied)
	case "answer":
		return e.answer(ctx, tx, c, cmd, drop2, applied)
	case "answer_for_owner":
		return e.answerForOwner(tx, c, cmd, drop2, applied)
	}
	return res, contract.Refuse(501, "the %q command is not available in this build", cmd.Kind)
}

// gateAnswer is the owner's approve or send back at the gate a card waits at (design 4.4 steps 6, 7). The answer must be for the position the sender saw: the gate, the
// placement, the round, the visit and the open request, or it is stale and recorded as dropped (design 4.9, R10).
func (e *eng) gateAnswer(ctx context.Context, tx Tx, c *card, cmd contract.Command, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	if cmd.Kind == "send_back" && cmd.Reason == "" && cmd.Option == "" {
		return contract.Result{}, contract.Refuse(400, "a reason is required to send work back")
	}
	if c.WFV == 0 || c.State != "waiting_gate" || c.Node != cmd.Node || (cmd.Placement != 0 && cmd.Placement != c.Placement) || (cmd.Round >= 0 && cmd.Round != c.totalRounds()) {
		where := "is " + c.State
		if c.Node != "" {
			where += " at " + c.Node
		}
		return drop2(fmt.Sprintf("%s is not waiting at that gate any more (the card %s). Reload the page.", c.key(), where))
	}
	if cmd.Visit != 0 && cmd.Visit != c.GateSeq {
		return drop2(fmt.Sprintf("%s came back to that gate since this page was drawn: the answer would belong to an older request. Reload the page.", c.key()))
	}
	if cmd.Item != 0 && !e.itemOpen(ctx, tx, c, cmd.Item) { // the request the sender answered must still be open (it closes whenever the card leaves the gate)
		return drop2(fmt.Sprintf("That request is closed: %s left the gate, or it was answered. Reload the page.", c.key()))
	}
	g := e.cardGraph(ctx, tx, c)
	n := g.Node(c.Node)
	if n.Type == graph.Stage { // the wait in front of Done for the grades (holdForGrades): Approve makes the card look again; there is nothing to send back to
		if cmd.Kind == "send_back" {
			return drop2(fmt.Sprintf("%s waits for its acceptance criteria to pass before Done; there is nothing to send back. Grade or edit the criteria on the card page.", c.key()))
		}
		if e.d.Notify != nil {
			e.d.Notify.ResolveInbox(tx.ctx, tx.Tx, "gate:"+c.gateKey(n.ID), "looked again")
		}
		e.hist(tx, cmd.By, "gate", "gate.recheck", c, 0, "asked to look at the criteria again before Done")
		if err := e.enter(tx, c, g, n.ID); err != nil {
			return contract.Result{}, err
		}
		return applied("looked again")
	}
	if cmd.Option != "" { // the option picked: it must be one the open request offers, and the command must be the way that option leads
		var offered []byte
		tx.Q1(`SELECT coalesce((SELECT options FROM ao.inbox_items WHERE idempotency_key=$1 AND status='open'), '[]')`, []any{"gate:" + c.gateKey(n.ID)}, &offered)
		d := decision.Parse(offered)
		o, ok := d.Option(cmd.Option)
		if !ok {
			return contract.Result{}, contract.Refuse(400, "choose one of: %s", strings.Join(d.Labels(), ", "))
		}
		if want := map[string]string{decision.GoOn: "approve", decision.SendBack: "send_back"}[o.LeadsTo]; want != cmd.Kind {
			return contract.Result{}, contract.Refuse(400, "%q does not %s: answer it with the button of that option", o.Label, strings.ReplaceAll(cmd.Kind, "_", " "))
		}
		cmd.Reason = "Chose: " + decision.Answer(o.Label, cmd.Reason)
	}
	var err error
	if cmd.Kind == "approve" {
		err = e.approve(tx, c, g, n, cmd.By, cmd.Reason, 0)
	} else {
		err = e.doSendBack(tx, c, g, n, cmd.By, cmd.Reason, 0)
	}
	if err != nil {
		return contract.Result{}, err
	}
	return applied(map[string]string{"approve": "approved", "send_back": "sent back"}[cmd.Kind])
}

// decide answers a waiting Decision from its Inbox item (design 4.9): the Decision is decided with the person's answer, the item resolved, one history row. The owner-only rule is
// the one at the top of command (M7); it also keeps the never-alone categories (settings never_alone) with a person, since no other sender can decide.
//   - An engine Decision is routed: "rounds exceeded" continue resets the count and sends the work back as the gate or the condition meant to, stop leaves the card Blocked;
//     the outside-effect answers go to decideOutside.
//   - An agent's Decision (file_decision, kind choice) is only recorded: the agent reads the answer on its next wake (history.md, delta.md: the decision.decided row), and a card
//     that waits at Done for it (stageTick, kind done) looks again now. It is answered with one of its options, or in words when it offers none.
func (e *eng) decide(ctx context.Context, tx Tx, c *card, cmd contract.Command, manifest *manifestOut, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	var kind, st string
	var dec *int64
	var owner *int64
	if err := tx.QueryRow(ctx, `SELECT kind, status, decision_id, card_id FROM ao.inbox_items WHERE id=$1`, cmd.Item).Scan(&kind, &st, &dec, &owner); err != nil || kind != "decision" || st != "open" || dec == nil || owner == nil || *owner != c.ID {
		return drop2(fmt.Sprintf("That question is closed: %s was answered, moved or re-run since. Reload the page.", c.key()))
	}
	var dkind, dstatus, node, title, key string
	var opts []byte
	if err := tx.QueryRow(ctx, `SELECT kind, status, coalesce(gate_node_id,''), title, options, coalesce(idempotency_key,'') FROM ao.decisions WHERE id=$1 AND card_id=$2`, *dec, c.ID).Scan(&dkind, &dstatus, &node, &title, &opts, &key); err != nil || (dkind != "engine" && dkind != "choice") || dstatus != "waiting" {
		return drop2(fmt.Sprintf("That question is closed: %s was answered, moved or re-run since. Reload the page.", c.key()))
	}
	options := decision.Parse(opts).Labels()
	answer, note := cmd.Option, strings.TrimSpace(cmd.Reason)
	switch {
	case dkind == "choice" && (answer == "" || len(options) == 0): // the owner's own words, beside the agent's options or where it offered none
		if answer = strings.TrimSpace(answer); answer == "" {
			answer = note
		}
		note = ""
		if answer == "" {
			return contract.Result{}, contract.Refuse(400, "an answer needs words")
		}
	case !slices.Contains(options, answer): // an engine question takes one of its words, with a note beside it
		return contract.Result{}, contract.Refuse(400, "choose one of: %s", strings.Join(options, ", "))
	}
	said := decision.Answer(answer, note)
	if dkind == "choice" && startsProposed(ctx, tx, cmd) { // before the Decision is decided: the move itself supersedes it, and a refusal leaves it waiting
		if why, err := e.startProposed(tx, c, cmd, manifest); err != nil {
			return contract.Result{}, err
		} else if why != "" {
			return drop2(why)
		}
	}
	// Nothing here asks whether the card is still blocked at that step: a waiting engine Decision and its open item exist only while it is (migration 0005 closes them in the
	// same transaction that takes the card out of Blocked), and the item was found open above. The rule is the trigger's, written once.
	tx.X(`UPDATE ao.decisions SET status='decided', chosen=$2, decided_by=$3, decided_at=now() WHERE id=$1`, *dec, answer, int64(cmd.By))
	tx.X(`UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer=$2 WHERE id=$1`, cmd.Item, said)
	e.hist(tx, cmd.By, "card", "decision.decided", c, 0, fmt.Sprintf("D-%d %s: %s", *dec, title, said))
	if dkind == "choice" {
		if c.WFV != 0 && c.State == "ready" {
			if at := e.cardGraph(ctx, tx, c).Node(c.Node); at != nil && at.Type == graph.Stage && at.Cfg.Kind == "done" {
				tx.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, c.ID)
			}
		}
		return applied("decided")
	}
	g := e.cardGraph(ctx, tx, c)
	n := g.Node(node)
	if cmd.Option != "stop" { // every way out of Blocked leaves a row: the report ends the wait there
		e.hist(tx, cmd.By, "card", "card.unblocked", c, 0, "no longer Blocked: "+cmd.Option)
	}
	switch cmd.Option {
	case "mark done", "publish again", "restore", "keep":
		if err := e.decideOutside(tx, c, g, n, cmd.Option); err != nil {
			return contract.Result{}, err
		}
		return applied(map[string]string{"mark done": "marked done", "publish again": "publishing again", "restore": "restoring", "keep": "kept"}[cmd.Option])
	}
	if cmd.Option == "continue" {
		count := node // only the count that stopped the card starts again
		if strings.Contains(key, ":conflict:q") {
			count = conflictRounds
		}
		e.restart(tx, c, count)
		tx.X(`UPDATE ao.cards SET blocked_tag=NULL, blocked_from_stage=NULL, restore_key=NULL WHERE id=$1`, c.ID)
		c.State = "ready"
		if n.Type == graph.Gate { // the send-back that was refused is followed now, as the first round of the new count
			if be, has := g.EdgeOf(node, graph.Back); has {
				if err := e.applyEdge(tx, c, g, be, "continued by the owner"); err != nil {
					return contract.Result{}, err
				}
			}
		} else { // a condition: route again from its last result
			tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
		}
	}
	return applied(map[string]string{"continue": "continued", "stop": "stopped"}[cmd.Option])
}

// decideOutside routes the owner's answer to a Decision about an outside effect (design 4.6, 4.9). The Decision is decided and its item resolved by the caller.
//
//	mark done      (publish state unknown): the effect is done, the workflow goes on; nothing is published.
//	publish again  (publish state unknown): the card is ready at the connector; publishKey now names a NEW key (this Decision is counted), so the next tick takes a fresh restore
//	               point, writes the new effect row and publishes once. This click is the only road to a second publish.
//	keep           (Live check failed, or the publish left the target broken): the change stays; the workflow follows the condition's pass edge.
//	restore        (Live check failed): the connector restores the point taken before the publish (restoreTick, called by the next tick); the card stays Blocked.
func (e *eng) decideOutside(tx Tx, c *card, g *graph.Graph, n *graph.Node, option string) error {
	if n == nil {
		return fmt.Errorf("the Decision names no node")
	}
	tx.X(`UPDATE ao.cards SET blocked_tag=NULL, blocked_from_stage=NULL, restore_key=NULL, state='ready', state_detail='', due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
	c.State = "ready"
	switch option {
	case "mark done":
		return e.afterPublish(tx, c, g, n, e.publishKey(tx, c, n), "marked done by the owner")
	case "publish again":
		return nil
	case "keep":
		if n.Type == graph.Connector { // the publish itself left the target broken: kept, the workflow goes on to the Live check as if it had published
			return e.afterPublish(tx, c, g, n, e.publishKey(tx, c, n), "kept by the owner after the publish broke the target")
		}
		to, ok := g.EdgeOf(n.ID, "pass")
		if !ok {
			return fmt.Errorf("condition %s has no pass edge", n.ID)
		}
		e.hist(tx, 0, "card", "card.routed", c, 0, n.Cfg.Name+": kept by the owner after a failed Live check")
		return e.enter(tx, c, g, to.To)
	}
	// restore: the effect row is committed first, the call follows in the next tick (connector.go restoreTick)
	var did int64
	tx.Q1(`SELECT id FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND gate_node_id=$2 AND chosen='restore' ORDER BY id DESC LIMIT 1`, []any{c.ID, n.ID}, &did)
	e.askRestore(tx, c, fmt.Sprintf("undo:%s:card:%s:p%d:%s:d%d", c.Slug, c.UID, c.Placement, n.ID, did), nil)
	return nil
}

// askRestore records the owner's request to restore: the effect row `started`, and the card's one pending restore (cards.restore_key, migration 0018) pointing at it. The tick runs that
// row and no other; Re-run re-asks that one and no other. A new request replaces the old one.
func (e *eng) askRestore(tx Tx, c *card, key string, output []byte) {
	tx.X(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id,output) VALUES ($1,'restore','verify_first','started',$2,$3,$4) ON CONFLICT DO NOTHING`, key, c.Project, c.ID, output)
	tx.X(`UPDATE ao.cards SET restore_key=$2 WHERE id=$1`, c.ID, key)
}

// RestorePointKinds: the two points of design 4.6. "start" is taken before Implement's first write (key restore:...:<node>), "gate" at the publish gate and again before the publish
// when it is older than the limit (key ...:g<round>:v<visit>...). The choice is a word the page and the engine share; the connector's own id is looked up here.
// RestorePointKinds is exported for the card page, which lists the same two points with the same SQL (one definition).
var RestorePointKinds = map[string]string{"start": `key !~ ':g[0-9]+:v[0-9]+'`, "gate": `key ~ ':g[0-9]+:v[0-9]+'`}

// restore is the owner's Restore button (design 4.6 "The owner's Restore names both points", 13.4): the card's connector puts the target back to one of the card's two restore points.
// Like the Live check's "restore" it only commits the effect row `started` (the point chosen kept in its output); the connector is called by the next tick (restoreTick, at the top of
// transition) and the card is Blocked OWNER afterwards, saying what was restored. Nothing is published here or after. The owner rule is the first switch of Apply (M7).
func (e *eng) restore(tx Tx, c *card, cmd contract.Command, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	cond, known := RestorePointKinds[cmd.Option]
	if !known {
		return contract.Result{}, contract.Refuse(400, "choose the restore point: start (before Implement) or gate (at the publish gate)")
	}
	if c.State == "starting" || c.State == "running" || c.State == "waiting_children" {
		return drop2(fmt.Sprintf("%s has work going on. Cancel the run first, then restore.", c.key()))
	}
	var have bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.effects WHERE kind='restore_point' AND status='done' AND card_id=$1 AND starts_with(key,$2) AND `+cond+`)`,
		[]any{c.ID, fmt.Sprintf("restore:%s:card:%s:p%d:", c.Slug, c.UID, c.Placement)}, &have)
	if !have {
		return drop2(fmt.Sprintf("%s has no restore point of that kind in this placement.", c.key()))
	}
	e.askRestore(tx, c, fmt.Sprintf("undo:%s:card:%s:p%d:owner:%s", c.Slug, c.UID, c.Placement, cmd.ID), mustJSON(map[string]any{"point": cmd.Option}))
	tx.X(`UPDATE ao.cards SET state='ready', state_detail='', blocked_tag=NULL, blocked_from_stage=NULL, due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
	c.State = "ready"
	e.hist(tx, cmd.By, "restore", "restore.asked", c, 0, "the owner asked to restore the point "+map[string]string{"start": "before Implement", "gate": "at the publish gate"}[cmd.Option])
	return applied("restoring")
}

// itemOpen: the Inbox item exists, belongs to this card and has not been answered, archived or withdrawn.
func (e *eng) itemOpen(ctx context.Context, tx Tx, c *card, item int64) bool {
	var st string
	var owner *int64
	if err := tx.QueryRow(ctx, `SELECT status, card_id FROM ao.inbox_items WHERE id=$1`, item).Scan(&st, &owner); err != nil {
		return false
	}
	return owner != nil && *owner == c.ID && st == "open"
}

func (e *eng) cancelRun(tx Tx, c *card, cmd contract.Command) bool {
	var n int
	tx.Q1(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running')`, []any{c.ID}, &n)
	if n == 0 {
		return false
	}
	tx.X(`UPDATE ao.runs SET cancel_requested_at=now() WHERE card_id=$1 AND status IN ('starting','running')`, c.ID)
	e.endRunsOfCard(tx, c, "cancelled", "", "cancelled by request")
	var who string // the name the person has, not their id
	tx.Q1(`SELECT name FROM ao.actors WHERE id=$1`, []any{int64(cmd.By)}, &who)
	e.blockCard(tx, c, "OWNER", "Cancelled by "+who, false)
	e.hist(tx, cmd.By, "run", "run.cancelled", c, 0, "run cancelled")
	return true
}

// rerun starts the step a Blocked card stopped at once more (design 4.9): new attempt at that node, same session, current versions. A card that has moved on gets a 409.
func (e *eng) rerun(ctx context.Context, tx Tx, c *card, cmd contract.Command, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	if c.State != "blocked" || (cmd.Node != "" && cmd.Node != c.Node) {
		return drop2(fmt.Sprintf("%s is not blocked at that step any more. Move it back first.", c.key()))
	}
	if cmd.Item != 0 && !e.itemOpen(ctx, tx, c, cmd.Item) { // a closed failure item is a request nobody can answer: the card was re-run or moved since
		return drop2(fmt.Sprintf("That request is closed: %s was re-run or moved since. Reload the page.", c.key()))
	}
	if c.Node == "" { // blocked in the Backlog: it stopped at no step
		return drop2(fmt.Sprintf("%s was blocked in the Backlog, so there is no step to run again. Move it back to the Backlog.", c.key()))
	}
	g := e.cardGraph(ctx, tx, c)
	said := ""
	if delegated(cmd) { // a re-run takes the card out of Blocked, so the table is asked for that move
		if why := delegatedRefusal(tx, c, cmd); why != "" {
			return drop2(why)
		}
		from, to := g.Implicit["blocked"].Key, c.BlockedIn
		if !g.CanMove(cmd.Role, from, to) {
			return drop2(notAllowed(tx, c, g, cmd, from, to))
		}
		if why := e.untickedNow(tx, c, cmd, from, to); why != "" {
			return drop2(why)
		}
		said = ": " + cmd.Reason
	}
	e.runAgain(tx, c, g, cmd.By, said)
	return applied("re-running")
}

// runAgain is what a re-run does to a Blocked card: ready again at the step it stopped at, as actor (0: Paranoia itself).
func (e *eng) runAgain(tx Tx, c *card, g *graph.Graph, actor contract.ActorID, said string) {
	tx.X(`UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer='rerun' WHERE card_id=$1 AND kind='failure' AND status='open'`, c.ID)
	tx.X(`UPDATE ao.effects SET status='started', ended_at=NULL WHERE key=(SELECT restore_key FROM ao.cards WHERE id=$1) AND status='failed'`, c.ID) // the restore the connector refused, if it is still the card's request, is asked again by Re-run, and only by it
	// a re-run at a gate is a new visit to it: the gate asks again with its own keys
	bump := 0
	if g.Node(c.Node) != nil && g.Node(c.Node).Type == graph.Gate {
		bump = 1
	}
	tx.X(`UPDATE ao.cards SET state='ready', state_detail='', blocked_tag=NULL, attempts=0, claimed_until=NULL, last_error=NULL, due_at=now(), waiting_since=NULL, gate_seq=gate_seq+$2 WHERE id=$1`, c.ID, bump)
	e.hist(tx, actor, "card", "card.rerun", c, 0, "re-run at "+c.Node+said)
}

// answer gives a parked card the owner's answer to the question its agent asked (design 5.5, 4.9): the question is resolved with the words, and the card is ready at the node that asked.
// The node starts a NEW run of the same agent from that position: a `deliver` that carries the answer (readLaunch finds it), a fresh deadline, and no attempt spent, because the
// retry budget counts retries and this is none. The Inbox item stays the owner's one control for it; a card that left the park took the question with it (migration 0008), so an item
// that is closed is a stale click.
func (e *eng) answer(ctx context.Context, tx Tx, c *card, cmd contract.Command, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	text := strings.TrimSpace(cmd.Option)
	if text == "" {
		text = strings.TrimSpace(cmd.Reason)
	} else if note := strings.TrimSpace(cmd.Reason); note != text {
		text = decision.Answer(text, note) // an option picked, with a note beside it
	}
	if text == "" {
		return contract.Result{}, contract.Refuse(400, "an answer needs words")
	}
	var kind, st string
	var owner *int64
	if err := tx.QueryRow(ctx, `SELECT kind, status, card_id FROM ao.inbox_items WHERE id=$1`, cmd.Item).Scan(&kind, &st, &owner); err != nil || kind != "question" || st != "open" || owner == nil || *owner != c.ID {
		return drop2(fmt.Sprintf("That question is closed: %s was answered, moved or re-run since. Reload the page.", c.key()))
	}
	if c.State != "waiting_owner" { // the question is open, but its agent has not ended its turn (an answer now would start a second run beside the live one)
		return drop2(fmt.Sprintf("%s is still working: its agent has asked but not ended its turn. Answer when the card waits for you.", c.key()))
	}
	tx.X(`UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer=$2 WHERE id=$1`, cmd.Item, text)
	tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
	e.hist(tx, cmd.By, "card", "card.answered", c, 0, "answered: "+text)
	return applied("answered")
}

// answerForOwner is the deputy-owner's answer to an agent's question, from a source it names. It is a command of its own: answer and Decider stay the owner's. A question its asker
// marked never-alone is refused.
func (e *eng) answerForOwner(tx Tx, c *card, cmd contract.Command, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	text, source := strings.TrimSpace(cmd.Option), strings.TrimSpace(cmd.Source)
	if text == "" || source == "" {
		return contract.Result{}, contract.Refuse(400, "an answer needs words and the source it comes from")
	}
	var mark string
	if err := tx.QueryRow(tx.ctx, `SELECT never_alone FROM ao.inbox_items WHERE id=$1 AND card_id=$2 AND kind='question' AND status='open'`, cmd.Item, c.ID).Scan(&mark); err == pgx.ErrNoRows {
		return drop2(fmt.Sprintf("That question is closed: %s was answered, moved or re-run since.", c.key()))
	} else if err != nil {
		return contract.Result{}, err
	}
	if mark != "" {
		return drop2("the question is marked never-alone (" + mark + "): only the owner answers it.")
	}
	if c.State != "waiting_owner" {
		return drop2(fmt.Sprintf("%s is still working: its agent has asked but not ended its turn.", c.key()))
	}
	said := text + " (answered by the deputy-owner for the owner; source: " + source + ")"
	tx.X(`UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer=$2 WHERE id=$1`, cmd.Item, said)
	tx.X(`UPDATE ao.cards SET state='ready', state_detail='', due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
	e.hist(tx, cmd.By, "card", "card.answered", c, 0, "answered: "+said)
	return applied("answered")
}
