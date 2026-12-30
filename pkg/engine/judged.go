package engine

// Publish merges only what was reviewed and tested (PAR-174). A run records the commit it was given (runs.head_sha). Before the merge of a code project, the commits of the card's
// branch that the code check and the test did not see are listed (clean merges of main are not counted); any of them sends the card back to the code check.

import (
	"agent_orchestrator/pkg/proof"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// The two ways a step judges the code before the publish.
const (
	judgeChecked = "checked" // an agent gate after a step that writes
	judgeTested  = "tested"  // a read-only agent whose verdict a condition reads
)

type judgeStep struct {
	What string   `json:"what"`
	Node string   `json:"node"`
	Seen string   `json:"seen,omitempty"` // the newest commit this step passed in this placement; "" = none
	gate string   // the gate whose owner approval also passes an escalated review
	on   string   // the result field that says passed
	pass []string // its passing values
}

// reaches: to is on the way from from, counted edges (back, loop) not followed.
func reaches(g *graph.Graph, from, to string) bool {
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(x string) bool {
		if x == to {
			return true
		}
		if seen[x] {
			return false
		}
		seen[x] = true
		for _, ed := range g.Out(x) {
			if !ed.Counted() && walk(ed.To) {
				return true
			}
		}
		return false
	}
	return walk(from)
}

// judgingSteps are the steps of the graph that judge written work on the way to a publish.
func judgingSteps(g *graph.Graph) []judgeStep {
	var publishes, writers []string
	for _, n := range g.Nodes {
		switch {
		case n.Type == graph.Connector && n.Cfg.Action == "publish":
			publishes = append(publishes, n.ID)
		case n.Type == graph.Agent && n.Cfg.Mode == "rw":
			writers = append(writers, n.ID)
		}
	}
	counts := func(node string) bool {
		return slices.ContainsFunc(writers, func(w string) bool { return w != node && reaches(g, w, node) }) &&
			slices.ContainsFunc(publishes, func(p string) bool { return reaches(g, node, p) })
	}
	var out []judgeStep
	add := func(s judgeStep) {
		if !slices.ContainsFunc(out, func(o judgeStep) bool { return o.Node == s.Node && o.What == s.What }) {
			out = append(out, s)
		}
	}
	for _, n := range g.Nodes {
		switch {
		case n.Type == graph.Checks: // every check judges; the ways in and out are the step's (a check hangs on it by a policy edge)
			if counts(n.ID) {
				for _, k := range g.ChecksOf(n.ID) {
					add(judgeStep{What: judgeChecked, Node: k.ID, gate: n.ID, on: "verdict", pass: []string{"approve", "pass"}})
				}
			}
		case n.Type == graph.Gate && n.Cfg.Gate == "agent":
			node := n.ID
			if n.Cfg.Consumes != "" {
				node = n.Cfg.Consumes
				if a := g.Node(node); a == nil || a.Type != graph.Agent || a.Cfg.Mode != "ro" {
					continue
				}
			}
			if counts(node) {
				add(judgeStep{What: judgeChecked, Node: node, gate: n.ID, on: "verdict", pass: []string{"approve", "pass"}})
			}
		case n.Type == graph.Condition:
			var pass []string
			for _, ed := range g.Out(n.ID) {
				if !ed.Counted() && ed.To != graph.ToBlocked && ed.To != graph.ToBacklog {
					pass = append(pass, ed.Kind)
				}
			}
			for _, id := range judgedBy(g, g.Node(n.ID)) {
				if counts(id) {
					add(judgeStep{What: judgeTested, Node: id, on: n.Cfg.On, pass: pass})
				}
			}
		}
	}
	return out
}

// judged reads what each judging step has seen of the card's branch: the commit of its newest passing run in this placement, or the commit the owner published without another round
// (commands.go publishUnreviewed) when that is newer and owner is true.
func (e *eng) judged(tx Tx, c *card, g *graph.Graph, owner bool) []judgeStep {
	steps := judgingSteps(g)
	for i := range steps {
		s := &steps[i]
		tx.Q1(`WITH passed AS (
				SELECT r.head_sha AS head, coalesce(r.ended_at, r.created_at) AS at FROM ao.runs r
				WHERE r.card_id=$1 AND r.status='ok' AND r.head_sha IS NOT NULL AND starts_with(r.run_key, $2)
					AND (r.result->>$3 = ANY($4) OR (r.result->>$3 = 'escalate' AND EXISTS (SELECT 1 FROM ao.decisions d
						WHERE d.card_id=$1 AND d.kind='gate' AND d.gate_node_id=$5 AND d.chosen='approve' AND d.status='decided' AND d.placement=$6)))
				UNION ALL
				SELECT payload->>'option', at FROM ao.commands WHERE card_id=$1 AND placement=$6 AND kind='publish_unreviewed' AND status='applied' AND $7)
			SELECT coalesce((SELECT head FROM passed ORDER BY at DESC LIMIT 1), '')`,
			[]any{c.ID, fmt.Sprintf("card:%s:p%d:%s:", c.UID, c.Placement, s.Node), s.on, s.pass, s.gate, c.Placement, owner}, &s.Seen)
	}
	return steps
}

// unseenBy lists the commits of head that some step did not see.
func (e *eng) unseenBy(ctx context.Context, slug, head string, steps []judgeStep) ([]contract.Commit, error) {
	var out []contract.Commit
	had := map[string]bool{}
	for _, s := range steps {
		list, err := e.d.Branches.Unseen(ctx, slug, head, s.Seen)
		if err != nil {
			return nil, err
		}
		for _, cm := range list {
			if !had[cm.SHA] {
				had[cm.SHA] = true
				out = append(out, cm)
			}
		}
	}
	return out, nil
}

// noteJudged keeps on the card's history which commit a judging step passed.
func (e *eng) noteJudged(tx Tx, c *card, g *graph.Graph, node string) {
	for _, s := range judgingSteps(g) {
		if s.Node != node {
			continue
		}
		var run int64
		var head string
		tx.Q1(`SELECT coalesce(max(id),0), coalesce((array_agg(head_sha ORDER BY id DESC))[1],'') FROM ao.runs WHERE card_id=$1 AND status='ok' AND head_sha IS NOT NULL AND starts_with(run_key, $2)`,
			[]any{c.ID, fmt.Sprintf("card:%s:p%d:%s:", c.UID, c.Placement, node)}, &run, &head)
		if head == "" {
			continue
		}
		e.hist(tx, 0, "gate", "publish."+s.What, c, run, fmt.Sprintf("%s %s commit %.12s", g.Node(node).Cfg.Name, map[string]string{judgeChecked: "checked", judgeTested: "tested"}[s.What], head))
	}
}

// UnseenRecord is what the publish effect's output keeps of a send-back for unseen commits: the card page and the next run's brief read it.
type UnseenRecord struct {
	Head    string            `json:"head"`
	Commits []contract.Commit `json:"unseen"`
	Steps   []judgeStep       `json:"steps"`
	Voided  []int64           `json:"voided"` // the gate approvals this send-back voided: the owner's override puts them back
	Stale   bool              `json:"stale"`  // something happened since: the override is no longer offered
}

// publishUnreviewed is the owner's "Publish without another round": the commits shown are accepted as they are, the approvals the send-back voided stand again and the card goes
// back to the publish, which still wants green checks. Bound to the head shown: anything else added since is unseen again (a clean merge of main is not).
func (e *eng) publishUnreviewed(ctx context.Context, tx Tx, c *card, cmd contract.Command, drop2 func(string) (contract.Result, error), applied func(string) (contract.Result, error)) (contract.Result, error) {
	reason := strings.TrimSpace(cmd.Reason)
	if reason == "" {
		return contract.Result{}, contract.Refuse(400, "a reason is required to publish without another round")
	}
	var key string
	var out []byte
	tx.Q1(`SELECT coalesce(max(key),''), coalesce(max(output::text),'') FROM (SELECT key, status, output FROM ao.effects WHERE card_id=$1 AND kind='publish' AND starts_with(key,$2)
		ORDER BY started_at DESC LIMIT 1) f WHERE status='failed'`, []any{c.ID, fmt.Sprintf("card:%s:p%d:", c.UID, c.Placement)}, &key, &out)
	var rec UnseenRecord
	if key == "" || json.Unmarshal(out, &rec) != nil || rec.Head == "" || rec.Stale || c.WFV == 0 || c.State == "idle" || c.State == "done" || (cmd.Placement != 0 && cmd.Placement != c.Placement) {
		return drop2(fmt.Sprintf("%s has moved on since this page was drawn. Reload the page.", c.key()))
	}
	if cmd.Option != rec.Head {
		return drop2(fmt.Sprintf("%s's branch is not at the commit this page showed. Reload the page.", c.key()))
	}
	var asked bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting')`, []any{c.ID}, &asked)
	if asked {
		return drop2(fmt.Sprintf("%s waits for your answer to a question. Answer it first.", c.key()))
	}
	g := e.cardGraph(ctx, tx, c)
	parts := strings.Split(key, ":")
	if len(parts) < 4 || g.Node(parts[3]) == nil {
		return contract.Result{}, fmt.Errorf("publish effect %q names no node of the workflow", key)
	}
	names := make([]string, 0, len(rec.Commits))
	for _, cm := range rec.Commits {
		names = append(names, fmt.Sprintf("%.8s (%q) %q", cm.SHA, cm.Author, cm.Subject))
	}
	why := fmt.Sprintf("Publish %.12s without another review or test: %s. Reason: %s", rec.Head, strings.Join(names, "; "), reason)
	if e.d.Notify != nil {
		if _, err := e.d.Notify.Decision(tx.ctx, tx.Tx, contract.DecisionRec{Key: fmt.Sprintf("card:%s:p%d:unreviewed:%s", c.UID, c.Placement, cmd.ID), Kind: "choice", Title: "Publish without another round on " + c.key(),
			Why: why, Chosen: "publish", Status: "decided", Project: c.Project, Card: c.ID, RaisedBy: contract.ActorID(e.sys), DecidedBy: cmd.By, Placement: c.Placement, Round: c.totalRounds()}); err != nil {
			return contract.Result{}, err
		}
	}
	e.endRunsOfCard(tx, c, "cancelled", "", "the owner published without another round")
	tx.X(`UPDATE ao.decisions SET status='decided' WHERE card_id=$1 AND id = ANY($2) AND status='superseded'`, c.ID, rec.Voided)
	tx.X(`UPDATE ao.cards SET blocked_tag=NULL, blocked_from_stage=NULL, restore_key=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID)
	staleUnseen(tx, c.ID)
	e.hist(tx, cmd.By, "gate", "publish.unreviewed", c, 0, why)
	if err := e.enter(tx, c, g, parts[3]); err != nil {
		return contract.Result{}, err
	}
	if !limited(g, g.StageOf(parts[3])) {
		e.leaveWip(tx, c)
	}
	return applied("publishing")
}

// sendBackUnseen takes the card from the publish back to the code check (the test where the graph has no code check) with the commits nobody saw, as a counted round of the publish.
func (e *eng) sendBackUnseen(x Tx, c *card, g *graph.Graph, n *graph.Node, key string, l ciLook) error {
	i := slices.IndexFunc(l.steps, func(s judgeStep) bool { return s.What == judgeChecked })
	to := l.steps[max(i, 0)].Node
	names := make([]string, 0, len(l.unseen))
	for _, cm := range l.unseen {
		names = append(names, fmt.Sprintf("%.8s (%q) %q", cm.SHA, cm.Author, cm.Subject))
	}
	why := fmt.Sprintf("the card's branch at %.12s holds commits that no review or test has seen: %s", l.head, strings.Join(names, "; "))
	if step := g.ChecksStepOf(to); step != nil { // a check does not run by itself: its step does
		to = step.ID
		why += ". The step " + step.Cfg.Name + " looks at it again"
	}
	rec := UnseenRecord{Head: l.head, Commits: l.unseen, Steps: l.steps}
	tx := x
	if err := tx.QueryRow(tx.ctx, `SELECT coalesce(array_agg(id), '{}') FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND status='decided' AND chosen='approve' AND gate_node_id = ANY($2)`,
		c.ID, g.GatesFrom(to)).Scan(&rec.Voided); err != nil && err != pgx.ErrNoRows {
		return err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := e.resolve(x, noticeKey(key), "the card was sent back"); err != nil {
		return err
	}
	e.wakeQueue(x, c)
	back := graph.Edge{From: n.ID, To: to, Kind: graph.Back}
	c.sendingBack("unseen", back.RoundKey())
	e.hist(x, 0, "gate", "publish.unseen", c, 0, n.Cfg.Name+": "+why+". Nothing was merged.")
	c.back = ""
	if err := e.applyEdge(x, c, g, back, why); err != nil {
		return err
	}
	x.X(`UPDATE ao.effects SET status='failed', output=(coalesce(output,'{}')-'turn'-'head')||$2, ended_at=now() WHERE key=$1`, key, b)
	return nil
}

// staleUnseen withdraws the offer to publish without another round: the card was sent back for something else, moved, or the offer was taken.
func staleUnseen(tx Tx, card int64) {
	tx.X(`UPDATE ao.effects SET output=output||'{"stale":true}' WHERE card_id=$1 AND kind='publish' AND output ? 'unseen'`, card)
}

// judgedBy are the read-only agent steps whose result the condition acts on. Of conditions in a row only the first acts on the verdict.
func judgedBy(g *graph.Graph, cond *graph.Node) (out []string) {
	ups, _ := g.Producers(cond.ID)
	for _, id := range ups {
		a := g.Node(id)
		if a.Type == graph.Agent && a.Cfg.Mode == "ro" && (cond.Cfg.On != "verdict" || slices.Contains(g.VerdictReaders(id), cond)) {
			out = append(out, id)
		}
	}
	return out
}

// noteRouted records what a condition's pass judged. A counted edge sends the work back and judges nothing.
func (e *eng) noteRouted(tx Tx, c *card, g *graph.Graph, node string, ed graph.Edge) {
	if ed.Counted() {
		return
	}
	for _, id := range judgedBy(g, g.Node(node)) {
		e.noteJudged(tx, c, g, id)
	}
}

// noteUnjudged says on the card when a merge was not one a code check or a test had judged.
func (e *eng) noteUnjudged(x Tx, c *card, n *graph.Node, key string, m merging) {
	var sha string // the request's head that was merged; the answer's sha is the base branch's commit, a merge commit on some hosts
	if m.Merge.CI != nil {
		sha = m.Merge.CI.SHA
	}
	judged := cmp.Or(m.head, e.pushedHead(x, key))
	if judged == "" && len(m.steps) > 0 {
		judged = m.steps[len(m.steps)-1].Seen
	}
	if len(m.steps) == 0 {
		e.hist(x, 0, "gate", "publish.unjudged", c, 0, "this workflow has no code check or test before "+n.Cfg.Name+": the merge was not judged by one")
	} else if sha != "" && judged != sha {
		e.hist(x, 0, "gate", "publish.unjudged", c, 0, fmt.Sprintf("the merged head is %.12s and Paranoia judged %.12s: the merge was not judged", sha, cmp.Or(judged, "none")))
	}
}

// withoutSite passes over a step only a project with a site has: to the pass edge of the condition after it.
func (e *eng) withoutSite(tx Tx, c *card, g *graph.Graph, to string) (string, error) {
	next := g.Node(to)
	if next == nil || !next.Cfg.OnlyWithSite || hasSite(tx, c.Project) {
		return to, nil
	}
	cond, _ := g.NextOf(to)
	pass, ok := g.EdgeOf(cond, "pass")
	if !ok {
		return "", fmt.Errorf("node %s is only for a project with a site and has no pass edge after it", to)
	}
	e.hist(tx, 0, "gate", "step.skipped", c, 0, next.Cfg.Name+": not run, the project has no site to look at")
	return pass.To, nil
}

// hasSite says the project names a running site: evidence kind web with an address.
func hasSite(tx Tx, project int64) bool {
	var raw []byte
	tx.Q1(`SELECT coalesce(evidence::text, '') FROM ao.projects WHERE id=$1`, []any{project}, &raw)
	d := proof.Parse(raw)
	return d.Kind == "web" && d.URL != ""
}
