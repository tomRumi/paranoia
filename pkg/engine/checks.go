package engine

// The code host's CI of a card's branch (PAR-57). Two connector nodes of a code project read it: the one with the action "checks", after the step that writes, and the publish. Each
// brings main into the card's branch, opens the merge request and looks at the CI of exactly that commit, with no agent running. Green (or no CI) goes on; a red CI or a conflict takes
// the node's back edge, a round like any send-back; anything the code host has not said yet, a silent host included, is a later look: never a failed attempt.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// gitTime is what bringing the branch up to date may take beside the connector's verbs: a fetch, the merge and a push.
const gitTime = 3 * time.Minute

// ciState is the connector's ci_status answer (pkg/connector code.go).
type ciState struct {
	State  string `json:"state"`
	SHA    string `json:"sha"`
	URL    string `json:"url"`
	Detail string `json:"detail"`
	Merged bool   `json:"merged"` // the card's request is merged and its branch holds nothing newer
	Runs   []struct {
		Workflow string `json:"workflow"`
		State    string `json:"state"`
		URL      string `json:"url"`
	} `json:"runs"`
}

func (s ciState) runs() string {
	var b strings.Builder
	for _, r := range s.Runs {
		fmt.Fprintf(&b, "%s: %s %s\n", r.Workflow, r.State, r.URL)
	}
	return b.String()
}

// What a look at the code host comes to.
const (
	lookOn        = "on"        // nothing to wait for: no code host, no branch work, or no CI
	lookMerged    = "merged"    // the request is merged already
	lookGreen     = "green"     // the CI of the head is green
	lookWait      = "wait"      // not said yet, the host silent included
	lookCancelled = "cancelled" // a run was cancelled or skipped and no job failed: a person re-runs it on the host
	lookRed       = "red"
	lookConflict  = "conflict"
	lookDiverged  = "diverged" // the branch moved both on the host and here
	lookUnseen    = "unseen"   // the publish only: the head holds commits no review or test saw
	lookEmpty     = "empty"    // the publish only: there is nothing to merge
)

type ciLook struct {
	kind   string
	head   string      // the head brought up to date and pushed at this visit; "" = bring it up to date at the next look
	base   string      // the commit of main this look brought in, "" if none
	moved  [][2]string // the numbered files that update renamed, old and new
	ci     ciState
	words  string
	log    connector.CILog
	unread string // why a failed job's log could not be read; "" = nothing to wait for
	files  []string
	steps  []judgeStep
	unseen []contract.Commit
	clean  bool // this look brought the base branch into the card\'s without a conflict
	merged map[string]contract.MergeStep
}

// updateBranch is Branches.Update with its failures sorted: a nil look means it worked.
func (e *eng) updateBranch(ctx context.Context, slug, cardKey string) (string, string, [][2]string, *ciLook) {
	head, base, moved, err := e.d.Branches.Update(ctx, slug, cardKey)
	var unnumbered interface{ Unnumbered() string }
	var conflict interface{ ConflictFiles() []string }
	var diverged interface{ Diverged() bool }
	switch {
	case err == nil:
		return head, base, moved, nil
	case errors.As(err, &conflict):
		return "", "", nil, &ciLook{kind: lookConflict, files: conflict.ConflictFiles()}
	case errors.As(err, &unnumbered):
		return "", "", nil, &ciLook{kind: lookConflict, words: unnumbered.Unnumbered()}
	case errors.As(err, &diverged) && diverged.Diverged():
		return "", "", nil, &ciLook{kind: lookDiverged, words: err.Error()}
	}
	return "", "", nil, silent("the card's branch could not be brought up to date: " + err.Error())
}

func silent(why string) *ciLook {
	return &ciLook{kind: lookWait, words: "Waiting for the code host, which did not answer: " + firstLine(why)}
}

// lookCI is one look, outside any transaction. head is the one already pushed at this visit ("": bring the branch up to date first), so a moving main does not restart a running CI.
// steps (the publish only) are what has judged the branch: a commit none of them saw ends the look before the merge request and its CI.
func (e *eng) lookCI(ctx context.Context, slug, cardKey, title, head string, steps []judgeStep) (out ciLook) {
	var base string
	var clean bool
	var moved [][2]string
	defer func() { out.base, out.moved, out.clean = base, moved, clean }()
	var st ciState
	if err := e.callConnector(ctx, slug, "ci_status", map[string]any{"card": cardKey}, &st); err != nil {
		l := silent("ci_status: " + err.Error())
		l.head = head
		return *l
	}
	if st.Merged {
		return ciLook{kind: lookMerged, ci: st}
	}
	if e.d.Branches == nil {
		return ciLook{kind: lookOn}
	}
	if head == "" {
		h, b, m, bad := e.updateBranch(ctx, slug, cardKey)
		base, moved = b, m
		if bad != nil {
			return *bad
		}
		clean = true
		if h == "" {
			return ciLook{kind: lookOn, ci: st}
		}
		head = h
	}
	fail := func(why string) ciLook {
		l := silent(why)
		l.head = head
		return *l
	}
	if len(steps) > 0 {
		unseen, err := e.unseenBy(ctx, slug, head, steps)
		if err != nil {
			l := silent("the branch's commits could not be read: " + err.Error()) // no head is kept: unjudged
			return *l
		}
		if len(unseen) > 0 {
			return ciLook{kind: lookUnseen, head: head, unseen: unseen, steps: steps}
		}
	}
	if err := e.callConnector(ctx, slug, "mr_open", map[string]any{"card": cardKey, "title": cardKey + ": " + title}, nil); err != nil {
		return fail("mr_open: " + err.Error())
	}
	st = ciState{}
	if err := e.callConnector(ctx, slug, "ci_status", map[string]any{"card": cardKey}, &st); err != nil {
		return fail("ci_status: " + err.Error())
	}
	if st.SHA != head { // the request shows another commit: an older CI says nothing about this one
		l := ciLook{kind: lookWait, head: head, ci: st, words: fmt.Sprintf("Waiting for the checks of %.12s: the merge request %s does not show that commit yet", head, st.URL)}
		if now, err := e.d.Branches.Head(ctx, slug, cardKey); err == nil && now != head {
			l.head = "" // the branch moved on: the next look reads and judges it again
		}
		return l
	}
	l := ciLook{head: head, ci: st}
	switch st.State {
	case "success":
		l.kind = lookGreen
	case "none":
		l.kind = lookOn
	case "failure":
		e.red(ctx, slug, cardKey, &l)
	case "cancelled":
		l.kind = lookCancelled
	default:
		l.kind, l.words = lookWait, fmt.Sprintf("Waiting for the checks of %s to pass. %s", st.URL, st.Detail)
	}
	return l
}

// checksTick is the connector node with the action "checks". Its effect row (kind ci_checks, `started` while the card waits there: the code host's webhook wakes it) keeps the pushed head.
func (e *eng) checksTick(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	if c.Connector == nil || e.d.Connector == nil || e.d.Branches == nil { // no code host: nothing to wait for
		return e.goOn(tx, c, g, n)
	}
	key := c.gateKey(n.ID) + ":checks"
	tx.X(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) VALUES ($1,'ci_checks','verify_first','started',$2,$3)
		ON CONFLICT (key) DO UPDATE SET status='started', output=NULL, ended_at=NULL WHERE ao.effects.status<>'started'`, key, c.Project, c.ID)
	head := e.pushedHead(tx, key)
	slug, cardKey, title := c.Slug, c.key(), c.Title
	steps := e.judged(tx, c, g, false)
	c.ask = &call{
		bound: e.connectorBound(tx, c, 5) + gitTime, // manifest, ci_status, mr_open, ci_status, ci_log
		do: func(ctx context.Context) (any, error) {
			code, err := e.codeProfile(ctx, slug)
			if err != nil {
				return *silent(err.Error()), nil
			}
			if !code {
				return ciLook{kind: lookOn}, nil
			}
			l := e.lookCI(ctx, slug, cardKey, title, head, nil)
			if (l.kind == lookOn || l.kind == lookGreen) && l.head != "" {
				l.merged = e.mergedSince(ctx, slug, l.head, steps)
			}
			return l, nil
		},
		apply: func(x Tx, c *card, res any, err error) error {
			if err != nil {
				return err
			}
			l := res.(ciLook)
			e.broughtUp(x, c, l.head, l.base, l.moved, l.clean)
			switch l.kind {
			case lookOn, lookMerged, lookGreen:
				e.noteMergeOnly(x, c, g, l.head, l.merged)
				if l.kind == lookGreen {
					e.greenEvidence(x, c, l.ci, l.ci.URL)
				}
				if l.kind == lookOn && l.ci.State == "none" && l.head != "" && l.ci.SHA == l.head { // going on is not a green: the history says nothing was checked
					e.histOnce(x, c, "connector.nochecks", fmt.Sprintf("No checks ran for %.12s: the repository has no CI for it and the base branch requires none", l.head))
				}
				if err := e.resolve(x, noticeKey(key), "the checks passed or there is nothing to wait for"); err != nil {
					return err
				}
				x.X(`UPDATE ao.effects SET status='done', ended_at=now() WHERE key=$1`, key)
				return e.goOn(x, c, g, n)
			}
			return e.afterLook(x, c, g, n, key, l)
		},
	}
	return nil
}

func (e *eng) goOn(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	to, ok := g.NextOf(n.ID)
	if !ok {
		return fmt.Errorf("connector node %s has no next edge", n.ID)
	}
	return e.enter(tx, c, g, to)
}

func (e *eng) pushedHead(tx Tx, key string) (head string) {
	tx.Q1(`SELECT coalesce((SELECT output->>'head' FROM ao.effects WHERE key=$1), '')`, []any{key}, &head)
	return head
}

// recheck leaves the card at its node with the words on it and looks again.
func (e *eng) recheck(x Tx, c *card, words string) {
	x.X(`UPDATE ao.cards SET state_detail=$2, due_at=now()+$3::interval, waiting_since=coalesce(waiting_since, now()) WHERE id=$1`, c.ID, words, secs(e.cfg.DecisionRecheck))
}

func noticeKey(effect string) string { return "ci:" + effect }

func (e *eng) resolve(x Tx, key, answer string) error {
	if e.d.Notify == nil {
		return nil
	}
	return e.d.Notify.ResolveInbox(x.ctx, x.Tx, key, answer)
}

func (e *eng) greenEvidence(x Tx, c *card, ci ciState, url string) {
	e.ciEvidence(x, c, fmt.Sprintf("CI success for %.12s (the code host's runs)", ci.SHA), ci.runs()+ci.Detail, url, true)
}

// ciEvidence records a CI result on the card (kind ci_run), which is also what an agent's delta shows of it (pkg/render). once: the same title is not written twice.
func (e *eng) ciEvidence(x Tx, c *card, title, body, url string, once bool) {
	x.X(`INSERT INTO ao.evidence(card_id, kind, title, body, url, created_by) SELECT $1, 'ci_run', $2, $3, NULLIF($4,''), $5
		WHERE NOT $6 OR NOT EXISTS (SELECT 1 FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title=$2)`, c.ID, title, body, url, e.sys, once)
}

// afterLook is the part of a look that both nodes treat alike: wait, and the ways back.
func (e *eng) afterLook(x Tx, c *card, g *graph.Graph, n *graph.Node, key string, l ciLook) error {
	e.broughtUp(x, c, l.head, l.base, l.moved, l.clean)
	keep := func() {
		x.X(`UPDATE ao.effects SET output=(coalesce(output,'{}')-'unseen')||$2 WHERE key=$1`, key, mustJSON(map[string]any{"head": l.head}))
	}
	var why, words string
	switch l.kind {
	case lookWait:
		keep()
		e.recheck(x, c, l.words)
		return nil
	case lookCancelled:
		keep()
		words = fmt.Sprintf("A check of %s was cancelled or skipped and none failed: re-run it on the code host, and the card goes on once it is green", l.ci.URL)
		e.recheck(x, c, words)
		if n.Cfg.Action == "publish" {
			e.stepAside(x, c, key)
		}
		if e.d.Notify == nil {
			return nil
		}
		_, err := e.d.Notify.Inbox(x.ctx, x.Tx, contract.InboxItem{Key: noticeKey(key), Kind: "notice", Card: c.ID, From: contract.ActorID(e.sys), GateNode: n.ID,
			Title: "Re-run the checks of " + c.key() + " in the code host", Sub: l.ci.URL, Body: words + ".\n\n" + l.ci.runs()})
		return err
	case lookDiverged:
		e.block(x, c, "INFRA", sentence(l.words)+". Settle it, then Re-run.")
		e.wakeQueue(x, c)
		return nil
	case lookUnseen:
		return e.sendBackUnseen(x, c, g, n, key, l)
	case lookEmpty:
		x.X(`UPDATE ao.effects SET status='failed', ended_at=now() WHERE key=$1`, key)
		e.wakeQueue(x, c)
		e.block(x, c, "INFRA", "The card's branch holds nothing beyond main, so there is nothing to publish. Nothing was merged. Move the card back if work is still missing.")
		return nil
	case lookConflict:
		if l.words != "" { // no file conflicts: a numbered file of the branch could not be given a new number
			why, words = e.unnumbered(x, c, l.words)
			break
		}
		files := strings.Join(l.files, ", ")
		e.ciEvidence(x, c, "Conflict with main: "+firstLine(files),
			"main could not be brought into the card's branch; no CI ran. Merge origin/main into the branch and settle these files:\n"+strings.Join(l.files, "\n"), "", false)
		why = "the card's branch conflicts with main in: " + files
		words = "The card's branch conflicts with main in: " + files + ". Nothing was merged."
	case lookRed:
		if l.unread != "" && e.awaitLog(x, key, l.ci.SHA) {
			keep()
			e.recheck(x, c, fmt.Sprintf("The CI of %.12s failed; reading its log again: %s", l.ci.SHA, firstLine(l.unread)))
			return nil
		}
		x.X(`UPDATE ao.effects SET output=output-'unread_sha'-'unread_since' WHERE key=$1`, key)
		url := cmp.Or(l.log.URL, l.ci.URL)
		e.ciEvidence(x, c, fmt.Sprintf("CI failure for %.12s (the code host's runs)", l.ci.SHA), redBody(l), url, false)
		why = fmt.Sprintf("the CI of %.12s failed: %s", l.ci.SHA, firstLine(l.ci.Detail))
		words = "The CI of the merge request " + l.ci.URL + " failed: " + sentence(l.ci.Detail) + ". Nothing was merged."
	default:
		return fmt.Errorf("a look of the kind %q has no way on", l.kind)
	}
	if err := e.resolve(x, noticeKey(key), "the checks have answered"); err != nil {
		return err
	}
	x.X(`UPDATE ao.effects SET status='failed', ended_at=now() WHERE key=$1`, key)
	e.wakeQueue(x, c)
	back, ok := g.EdgeOf(n.ID, graph.Back)
	if !ok { // a workflow from before the way back
		e.block(x, c, "INFRA", words+" Fix it on the card's branch, then Re-run.")
		return nil
	}
	kind, count := "ci", back.RoundKey()
	if l.kind == lookConflict {
		kind, count = "conflict", conflictRounds
	}
	c.sendingBack(kind, count)
	e.hist(x, 0, "gate", "connector.sent_back", c, 0, n.Cfg.Name+": "+why)
	c.back = ""
	return e.countEdge(x, c, g, back, count, why)
}

// unnumbered records why a new numbered file of the branch could not be given its number (gitsync.sh renumber), and says it for the way back.
func (e *eng) unnumbered(x Tx, c *card, reason string) (why, words string) {
	e.ciEvidence(x, c, "Conflict with main: a new numbered file needs a new number",
		"main could not be brought into the card's branch; no CI ran: "+reason+"\nMerge origin/main into the branch, give its new files numbers above the highest of main, and name them by their file names.", "", false)
	return "a new numbered file of the card's branch needs a new number: " + reason, "The card's branch cannot take main: " + sentence(reason) + ". Nothing was merged."
}

// emptyLook is a publish that found nothing beyond main: a request that still shows a commit is looked at again, else there is nothing to publish.
func emptyLook(l ciLook) ciLook {
	if l.ci.SHA == "" {
		return ciLook{kind: lookEmpty, base: l.base, moved: l.moved, clean: l.clean}
	}
	return ciLook{kind: lookWait, base: l.base, moved: l.moved, clean: l.clean, words: fmt.Sprintf("Waiting: the card's branch holds nothing beyond main, but the merge request %s still shows %.12s. Nothing was merged.", l.ci.URL, l.ci.SHA)}
}

// codePublish is one look of a code project's publish: the same update and CI as the checks node, then the merge, which the connector does only when the CI of the head is green. The
// request merged already is asked first and merged without an update: the merge deletes the branch, and a push would make it again.
func (e *eng) codePublish(ctx context.Context, slug, cardKey, title, head string, steps []judgeStep) any {
	l := e.lookCI(ctx, slug, cardKey, title, head, steps)
	var m merging
	var err error
	switch l.kind {
	case lookMerged:
		err = e.callConnector(ctx, slug, "merge", map[string]any{"card": cardKey}, &m.Merge)
	case lookOn, lookGreen:
		if l.head == "" { // without a judged commit there is no merge
			return emptyLook(l)
		}
		m, err = e.mergeRequest(ctx, slug, cardKey, title, l.head)
	default:
		return l
	}
	if err != nil {
		w := silent(err.Error())
		w.head, w.base, w.clean = l.head, l.base, l.clean
		return *w
	}
	switch ci := m.Merge.CI; {
	case m.Merge.Result == "ci_not_green" && ci != nil && ci.State == "failure":
		red := ciLook{head: l.head, base: l.base, clean: l.clean, ci: *ci}
		if red.ci.URL == "" {
			red.ci.URL = m.Merge.URL
		}
		e.red(ctx, slug, cardKey, &red)
		return red
	case m.Merge.Result == "ci_not_green" && ci != nil && ci.State == "cancelled":
		return ciLook{kind: lookCancelled, head: l.head, base: l.base, clean: l.clean, ci: *ci}
	}
	m.head, m.base, m.moved, m.clean, m.steps = l.head, l.base, l.moved, l.clean, steps
	return m
}
