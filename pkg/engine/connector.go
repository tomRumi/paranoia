package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/graph"
)

// The connector verbs the engine uses (design 4.6). The engine knows no outside system: it calls the project's connector by these names.
//
//	manifest      -> {verbs, publish_is_noop}   asked once, when a card is placed (binding: design 4.2)
//	restore_point -> {id, size_bytes, detail}   key is the effect key: asking twice with one key must not take two points
//	verify        -> {verified, detail}
//	effect_check  -> {state: applied | not_applied | unknown}
//	publish       -> {ok, url, summary[, broken]}  key is the effect key: the connector de-duplicates by it. `broken` is the product's own words (pkg/connector guard, the one place that
//	                                               compares the target's health before and after a change) saying the publish RAN and the target does not work now
//
// A connector of the code profile (manifest "profile": "code", pkg/connector code.go: a repository host) serves the same nodes with its own verbs; the engine asks the manifest which:
//
//		branch_open   -> {branch, sha, url}            the restore point of a code project: main changes only by the merge, so the card's branch made from it is the way back
//		mr_open       -> {number, url, sha}            the publish, part 1: the card's merge request (asked again, it finds the same one)
//		merge         -> {result, url, sha, ci, detail} the publish, part 2: the connector merges only once the request's CI is green, and answers with that CI (R20), recorded as ci_run
//	  ci_status     -> {state, sha, url, runs, merged, detail} the CI of the request's head (checks.go): success, pending, failure, cancelled or none
//	  ci_log        -> {check, url, log}             the failed job of a commit and the end of its log
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

type manifestOut struct {
	Verbs         []string `json:"verbs"`
	PublishIsNoop bool     `json:"publish_is_noop"`
	Profile       string   `json:"profile"`
}

// codeProfile asks the project's connector whether it is a code one (its manifest: no network, it reads the config). Every outside call of a code project's connector node
// starts with it, so the engine keeps no copy of what the connector is.
func (e *eng) codeProfile(ctx context.Context, slug string) (bool, error) {
	var m manifestOut
	if err := e.callConnector(ctx, slug, "manifest", nil, &m); err != nil {
		return false, fmt.Errorf("manifest: %v", err)
	}
	return m.Profile == "code", nil
}

// manifestFor asks the project's connector what it offers, for a card that is about to be placed (nil when no placement follows or the project names none). The
// connector is an outside call, so it is asked before the card's row is locked and answered into place().
func (e *eng) manifestFor(ctx context.Context, tx Tx, card int64) (*manifestOut, error) {
	var connector *string
	var slug, state string
	var cfg []byte
	if err := tx.QueryRow(ctx, `SELECT p.connector, p.slug, c.state, p.connector_config FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, card).Scan(&connector, &slug, &state, &cfg); err != nil || connector == nil || state != "idle" {
		return nil, nil
	}
	if e.d.Connector == nil {
		return nil, contract.Refuse(409, "the project names the connector %q and this build has none wired, so the card cannot be placed", *connector)
	}
	cctx, cancel := context.WithTimeout(ctx, connlimit.OfJSON(cfg)+e.cfg.TxTimeout) // one connector call: its project's limit, and the answer's time
	defer cancel()
	var m manifestOut
	if err := e.callConnector(cctx, slug, "manifest", nil, &m); err != nil {
		return nil, contract.Refuse(409, "the connector of %s did not answer its manifest: %v", slug, err)
	}
	return &m, nil
}

// connectorBound is how long an ask of `calls` connector verbs in a row may take: each verb is cut by the broker at the project's limit (connlimit, the one number), plus one TxTimeout
// for the answer to travel back. The engine holds no transaction and no lock while it waits (tick: the transition is committed, do() runs, apply() commits in a new transaction).
func (e *eng) connectorBound(tx Tx, c *card, calls int) time.Duration {
	var cfg []byte
	tx.Q1(`SELECT connector_config FROM ao.projects WHERE id=$1`, []any{c.Project}, &cfg)
	return time.Duration(calls)*connlimit.OfJSON(cfg) + e.cfg.TxTimeout
}

// callConnector calls one verb and reads the answer into out (nil: not read).
func (e *eng) callConnector(ctx context.Context, project, verb string, in, out any) error {
	raw, err := e.d.Connector.Call(ctx, project, verb, in)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("connector %s: unreadable answer: %v", verb, err)
	}
	return nil
}

// pointWords is how a restore point is named to the owner: a branch point (id branch@sha) by its branch and a 12-character sha, as git and the image page shorten it; any other
// point by its id. The full id stays the point's data (the effect's output).
func pointWords(rp restorePoint) string {
	if i := strings.LastIndexByte(rp.ID, '@'); rp.Branch != "" && i == len(rp.Branch) && rp.ID[:i] == rp.Branch && len(rp.ID)-i-1 > 12 {
		return rp.ID[:i+1+12] // the id cut after 12 characters of its sha
	}
	return rp.ID
}

// ensureRestorePoint takes a restore point for this key, once, and checks it (design 4.6: "failed or unverified: Blocked INFRA, no wake"). It returns true when the
// point exists and the node may go on; otherwise it has asked for the outside call (the effect row is committed 'started' first) or blocked the card. The key is an
// effect key: a second ask for the same key (a retried tick, a send-back round that reuses the point) finds the row done and takes nothing.
func (e *eng) ensureRestorePoint(tx Tx, c *card, key, what string) bool {
	var status string
	if err := tx.QueryRow(tx.ctx, `SELECT status FROM ao.effects WHERE key=$1`, key).Scan(&status); err == nil && status == "done" {
		return true
	}
	if e.d.Connector == nil {
		e.restorePointFailed(tx, c, key, what, "this build has no connector wired")
		return false
	}
	tx.X(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) VALUES ($1,'restore_point','verify_first','started',$2,$3)
		ON CONFLICT (key) DO UPDATE SET status='started', output=NULL, ended_at=NULL`, key, c.Project, c.ID)
	slug, cardKey := c.Slug, c.key()
	c.ask = &call{
		bound: e.connectorBound(tx, c, 4), // manifest, then check, restore_point, verify (or branch_open)
		do: func(ctx context.Context) (any, error) {
			if code, err := e.codeProfile(ctx, slug); err != nil {
				return nil, err
			} else if code {
				var b struct {
					Branch string `json:"branch"`
					SHA    string `json:"sha"`
					URL    string `json:"url"`
				}
				if err := e.callConnector(ctx, slug, "branch_open", map[string]any{"card": cardKey}, &b); err != nil {
					return nil, fmt.Errorf("branch_open: %v", err)
				}
				return restorePoint{ID: b.Branch + "@" + b.SHA, Branch: b.Branch, URL: b.URL}, nil
			}
			// readiness row connector_check (design 4.6 `check`: "readiness before a restore point or publish"): a connector that is not ready is not asked for a point
			var chk struct {
				OK       bool     `json:"ok"`
				Problems []string `json:"problems"`
			}
			if err := e.callConnector(ctx, slug, "check", nil, &chk); err != nil {
				return nil, fmt.Errorf("check: %v", err)
			}
			if !chk.OK {
				return nil, fmt.Errorf("the connector's check is not ok (%s)", strings.Join(chk.Problems, "; "))
			}
			var rp restorePoint
			if err := e.callConnector(ctx, slug, "restore_point", map[string]any{"key": key, "card": cardKey}, &rp); err != nil {
				return nil, err
			}
			var v struct {
				Verified bool   `json:"verified"`
				Detail   string `json:"detail"`
			}
			if err := e.callConnector(ctx, slug, "verify", map[string]any{"id": rp.ID}, &v); err != nil {
				return nil, fmt.Errorf("verify: %v", err)
			}
			if !v.Verified || rp.ID == "" {
				return nil, fmt.Errorf("the point %q did not verify (%s)", rp.ID, v.Detail)
			}
			return rp, nil
		},
		apply: func(x Tx, c *card, res any, err error) error {
			if err != nil {
				e.restorePointFailed(x, c, key, what, err.Error())
				return nil
			}
			rp := res.(restorePoint)
			out := map[string]any{"id": rp.ID, "size_bytes": rp.Size, "verified": true, "verified_at": time.Now().UTC().Format(time.RFC3339)}
			how := "restore point " + pointWords(rp) + " for " + what
			if rp.Branch != "" {
				out["branch"], out["url"] = rp.Branch, rp.URL
				how = "the card's branch " + pointWords(rp) + " for " + what + ": main changes only by the merge " + rp.URL
			}
			x.X(`UPDATE ao.effects SET status='done', output=$2, ended_at=now() WHERE key=$1`, key, mustJSON(out))
			e.hist(x, 0, "infra", "restore_point.taken", c, 0, how)
			x.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, c.ID) // the node goes on at once, with the point taken
			return nil
		},
	}
	return false
}

type restorePoint struct {
	ID     string `json:"id"`
	Size   int64  `json:"size_bytes"`
	Branch string `json:"-"` // a code project's: the card's branch on the host, and its page
	URL    string `json:"-"`
}

func (e *eng) restorePointFailed(tx Tx, c *card, key, what, why string) {
	tx.X(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id,output) VALUES ($1,'restore_point','verify_first','failed',$2,$3,$4)
		ON CONFLICT (key) DO UPDATE SET status='failed', output=EXCLUDED.output`, key, c.Project, c.ID, []byte(`{"verified":false}`))
	e.block(tx, c, "INFRA", fmt.Sprintf("The restore point for %s could not be taken: %s. Nothing was written; fix the connector, then Re-run.", what, why))
}

// restoreKey names a restore point of this card at this node of this placement.
func (c *card) restoreKey(node string) string {
	return fmt.Sprintf("restore:%s:card:%s:p%d:%s", c.Slug, c.UID, c.Placement, node)
}

// gateNeedsRestorePoint: the gate lists a restore point as evidence it requires (the publish gate), design 4.4 step 1.
func gateNeedsRestorePoint(n *graph.Node) bool {
	for _, ev := range n.Cfg.Evidence {
		if ev.Kind == "restore_point" && ev.Required {
			return true
		}
	}
	return false
}

// published is what asking the connector about a publish comes to: the effect_check state and, when it said not_applied, the answer of the publish that followed.
type published struct {
	State   string `json:"state"`
	OK      bool   `json:"ok"`
	URL     string `json:"url"`
	Summary string `json:"summary"`
	// Broken is set by the guard (pkg/connector) when the publish ran and the target does not work after it: the effect happened, and the owner is asked restore or keep at once.
	Broken string `json:"broken"`
}

// connectorTick is the publish step (design 4.6, "Publish, in full"). Two ticks, so the effect row is committed BEFORE the outside call:
//
//	tick 1: no effect row: write it `started`, commit.
//	tick 2: the row says started (or failed, after a Re-run): ask effect_check. applied -> done. not_applied -> publish with the same key. unknown -> never again by itself.
//
// A crash between the outside call and the commit of `done` leaves `started`; the next tick asks effect_check, which says applied: nothing is published twice.
func (e *eng) connectorTick(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	if n.Cfg.Action == "checks" {
		return e.checksTick(tx, c, g, n)
	}
	if n.Cfg.Action != "publish" {
		e.block(tx, c, "INFRA", fmt.Sprintf("The connector node %q has the action %q; this build knows publish and checks.", n.Cfg.Name, n.Cfg.Action))
		return nil
	}
	if c.Connector == nil || e.d.Connector == nil {
		e.block(tx, c, "INFRA", "The workflow reached a connector node and this project has no connector wired.")
		return nil
	}
	key := e.publishKey(tx, c, n)
	var status string
	if err := tx.QueryRow(tx.ctx, `SELECT status FROM ao.effects WHERE key=$1`, key).Scan(&status); err != nil { // no row: tick 1
		if !e.ensureFreshRestorePoint(tx, c, n) { // design 4.6 "checked again right before the publish": older than the limit means take another, without asking the owner again
			return nil
		}
		tx.X(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) VALUES ($1,'publish','verify_first','started',$2,$3) ON CONFLICT DO NOTHING`, key, c.Project, c.ID)
		tx.X(`UPDATE ao.cards SET state_detail='Publishing', due_at=now() WHERE id=$1`, c.ID)
		return nil
	}
	if status == "done" {
		return e.afterPublish(tx, c, g, n, key, "already published")
	}
	if ahead := e.publishTurn(tx, c, key); ahead != "" {
		e.recheck(tx, c, "Waiting for "+ahead+" to be published")
		return nil
	}
	slug, cardKey, uid, title, head, steps := c.Slug, c.key(), c.UID, c.Title, e.pushedHead(tx, key), e.judged(tx, c, g, true)
	c.ask = &call{
		// manifest, then effect_check and publish (the guard's health looks are inside the publish call, within the one limit); a code project's look and merge are longer (checks.go)
		bound: e.connectorBound(tx, c, 7) + gitTime,
		do: func(ctx context.Context) (any, error) {
			if code, err := e.codeProfile(ctx, slug); err != nil {
				return nil, err
			} else if code {
				return e.codePublish(ctx, slug, cardKey, title, head, steps), nil
			}
			return e.publishTarget(ctx, slug, key, cardKey, uid)
		},
		apply: func(x Tx, c *card, res any, err error) error {
			if err != nil {
				return err // the attempt is counted; three failures Block the card with the reason
			}
			switch r := res.(type) {
			case merging:
				return e.afterMerge(x, c, g, n, key, r)
			case ciLook:
				return e.afterLook(x, c, g, n, key, r)
			}
			pub := res.(published)
			switch {
			case pub.State == "applied":
				return e.afterPublish(x, c, g, n, key, "the connector had applied it already")
			case pub.State == "not_applied" && pub.Broken != "":
				// The publish RAN and the target does not work after it (the guard compared the health before and after: the one comparison). It is applied, not refused: the effect is done, with
				// the connector's words and what it touched; the owner is asked restore or keep at once, the same question as a failed Live check (askRestoreOrKeep).
				x.X(`UPDATE ao.effects SET status='done', output=$2, ended_at=now() WHERE key=$1`, key, mustJSON(map[string]any{"url": pub.URL, "broken": pub.Broken}))
				e.hist(x, 0, "gate", "connector.broken", c, 0, n.Cfg.Name+": the publish ran, but the target does not work: "+pub.Broken)
				return e.askRestoreOrKeep(x, c, n.ID, "The publish ran, but the target does not work: "+pub.Broken+".")
			case pub.State == "not_applied" && pub.OK:
				// the connector's own words (pub.Summary) go to the card's history with the url
				x.X(`UPDATE ao.effects SET output=$2 WHERE key=$1`, key, mustJSON(map[string]any{"url": pub.URL})) // what the publish touched (the Live check and the tester are told it)
				return e.afterPublish(x, c, g, n, key, "published "+pub.URL+": "+pub.Summary)
			case pub.State == "not_applied":
				x.X(`UPDATE ao.effects SET status='failed', output=$2, ended_at=now() WHERE key=$1`, key, mustJSON(map[string]any{"summary": pub.Summary}))
				e.block(x, c, "INFRA", "The publish was refused by the connector: "+pub.Summary+". Nothing is published. Fix it, then Re-run.")
				return nil
			}
			// Design 4.6: never publishes again by itself. The Live check (ro) looks first and what it saw goes on the Decision; the Decision itself is filed when the check has ended
			// (conditionTick, unknownAfterLiveCheck). A graph with no read-only Live check after the publish asks at once, with the connector's words only.
			x.X(`UPDATE ao.effects SET status='unknown', ended_at=now() WHERE key=$1`, key)
			if lc := liveCheckAfter(g, n); lc != nil {
				e.hist(x, 0, "gate", "connector.unknown", c, 0, "publish state unknown (effect_check says "+strings.TrimSpace(pub.State)+"): the Live check looks before the owner is asked")
				return e.enter(x, c, g, lc.ID)
			}
			return e.askPublishUnknown(x, c, n, strings.TrimSpace(pub.State), "")
		},
	}
	return nil
}

// publishTarget is the outside half of any other target's publish: effect_check first, and publish only when nothing was applied.
func (e *eng) publishTarget(ctx context.Context, slug, key, cardKey, uid string) (published, error) {
	var pub published
	if err := e.callConnector(ctx, slug, "effect_check", map[string]any{"key": key}, &pub); err != nil {
		return pub, err
	}
	if pub.State == "not_applied" {
		var done published
		if err := e.callConnector(ctx, slug, "publish", map[string]any{"key": key, "card": cardKey, "ref": uid}, &done); err != nil {
			return pub, err
		}
		pub.OK, pub.URL, pub.Summary, pub.Broken = done.OK, done.URL, done.Summary, done.Broken
	}
	return pub, nil
}

// liveCheckAfter is the read-only agent node the publish leads to (the graph's Live check), or nil.
func liveCheckAfter(g *graph.Graph, publish *graph.Node) *graph.Node {
	to, ok := g.NextOf(publish.ID)
	if !ok {
		return nil
	}
	if lc := g.Node(to); lc != nil && lc.Type == graph.Agent && lc.Cfg.Mode == "ro" {
		return lc
	}
	return nil
}

// publishBefore is the connector node whose Live check this condition routes: the condition reads a read-only agent that a connector leads to by a next edge.
func publishBefore(g *graph.Graph, cond *graph.Node) (publish, live *graph.Node) {
	ups, _ := g.Producers(cond.ID)
	for _, id := range ups {
		for _, ed := range g.Edges {
			if ed.To != id || ed.Kind != graph.Next {
				continue
			}
			if p := g.Node(ed.From); p != nil && p.Type == graph.Connector && p.Cfg.Action == "publish" {
				if lc := liveCheckAfter(g, p); lc != nil && lc.ID == id {
					return p, lc
				}
			}
		}
	}
	return nil, nil
}

// unknownAfterLiveCheck: the Live check that was started because the publish state is unknown has ended. The card goes back to the connector node, where Re-run asks the connector again, and
// the owner is asked, with what the check saw on the Decision and the Inbox item (design 4.6). Nothing is published here.
func (e *eng) unknownAfterLiveCheck(tx Tx, c *card, g *graph.Graph, publish, live *graph.Node) error {
	v := e.lastVerdict(tx, c, live.ID)
	saw := "The Live check (read-only) found no result."
	if v.ok {
		sum := cut.Keep(strings.TrimSpace(v.summary))
		saw = fmt.Sprintf("The Live check (read-only, run %d) reported %s: %s", v.run, v.v, sum)
	}
	if err := e.enter(tx, c, g, publish.ID); err != nil {
		return err
	}
	return e.askPublishUnknown(tx, c, publish, "unknown", saw)
}

// askPublishUnknown blocks the card at the connector node and files the Decision "Publish state unknown" (kind engine; mark done / publish again): the one place that words it.
func (e *eng) askPublishUnknown(x Tx, c *card, n *graph.Node, state, saw string) error {
	msg := "Whether the publish happened is unknown (effect_check says " + state + "). The engine never publishes again by itself: mark it done, publish again (a new effect key), or Re-run to ask the connector again."
	if saw != "" {
		msg = saw + "\n\n" + msg
	}
	e.blockCard(x, c, "INFRA", msg, false)
	return e.askOwner(x, c, n.ID, publishVerb(c), "Publish state unknown on "+c.key(), c.key()+": the publish state is unknown", "Mark done or publish again", msg, []string{"mark done", "publish again"})
}

// publishKey is the effect key of the publish now at this connector node: the visit's key, and a new one for every "publish again" the owner chose at it (design 4.6: the
// owner's click "calls publish with a new key"). Nothing else makes a second key, so a second publish call needs the owner's decision.
func (e *eng) publishKey(tx Tx, c *card, n *graph.Node) string {
	key := c.gateKey(n.ID) + ":publish"
	var again int
	tx.Q1(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND gate_node_id=$2 AND placement=$3 AND chosen='publish again' AND idempotency_key LIKE $4`,
		[]any{c.ID, n.ID, c.Placement, "%:" + publishVerb(c) + ":q%"}, &again)
	if again > 0 {
		key += fmt.Sprintf(":again%d", again)
	}
	return key
}

// publishVerb is the verb of this visit's "publish state unknown" Decisions in their keys (design 4.6: card:<uid>:p<placement>:<gate>:g<round>:<verb>): one visit, one count of "publish again".
func publishVerb(c *card) string { return fmt.Sprintf("publish.v%d", c.GateSeq) }

// ensureFreshRestorePoint: the publish needs a restore point newer than restore_point_max_age_minutes (a GUI setting). The card's newest point of this placement counts, whichever
// node took it; when it is older, another is taken under a key of the publish (refresh 0, 1, ... so a Re-run after a long wait takes a newer one, never the old one again).
func (e *eng) ensureFreshRestorePoint(tx Tx, c *card, n *graph.Node) bool {
	limit := setting(tx, "restore_point_max_age_minutes", 60)
	var fresh bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.effects WHERE kind='restore_point' AND status='done' AND card_id=$1 AND starts_with(key, $2) AND ended_at > now() - ($3 * interval '1 minute'))`,
		[]any{c.ID, fmt.Sprintf("restore:%s:card:%s:p%d:", c.Slug, c.UID, c.Placement), limit}, &fresh)
	if fresh {
		return true
	}
	base := c.restoreKey(n.ID) + fmt.Sprintf(":g%d:v%d:publish", c.totalRounds(), c.GateSeq)
	for i := 0; ; i++ {
		key := base + fmt.Sprintf(":refresh%d", i)
		var st string
		if err := tx.QueryRow(tx.ctx, `SELECT status FROM ao.effects WHERE key=$1`, key).Scan(&st); err != nil || st != "done" {
			return e.ensureRestorePoint(tx, c, key, "the publish")
		}
	}
}

func (e *eng) afterPublish(tx Tx, c *card, g *graph.Graph, n *graph.Node, key, how string) error {
	tx.X(`UPDATE ao.effects SET status='done', ended_at=now() WHERE key=$1`, key)
	e.hist(tx, 0, "gate", "connector.published", c, 0, n.Cfg.Name+": "+how)
	e.wakeQueue(tx, c)
	e.wakePlaces(tx, c.Project)
	to, ok := g.NextOf(n.ID)
	if !ok {
		return fmt.Errorf("connector node %s has no next edge", n.ID)
	}
	to, err := e.withoutSite(tx, c, g, to)
	if err != nil {
		return err
	}
	return e.enter(tx, c, g, to)
}

// restoreAnswer is the connector's answer to `restore` (pkg/connector Validate). ok:false alone is a refusal: nothing was restored. ok:false with ran:true is a restore that ran on the
// target and did not end clean: its own check after it differs, it stopped part way (detail says which), or the target does not work after it (the guard, pkg/connector/guard.go).
type restoreAnswer struct {
	OK     bool   `json:"ok"`
	Ran    bool   `json:"ran"`
	Detail string `json:"detail"`
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// restoreTick carries out the owner's "restore" (Live check failed): the connector restores the card's newest restore point of this placement, the one taken before the publish.
// The card's request (cards.restore_key, an effect row `started`) was committed by the decision or by the owner's Restore button (commands.go askRestore); the answer is recorded with the call's, and the card is Blocked again, saying what was restored. It returns true when
// a restore is pending (the tick has done what it does).
func (e *eng) restoreTick(tx Tx, c *card) bool {
	var key, chosen string
	if err := tx.QueryRow(tx.ctx, `SELECT e.key, coalesce(e.output->>'point','') FROM ao.effects e JOIN ao.cards c ON c.restore_key=e.key WHERE c.id=$1 AND e.status='started'`, c.ID).Scan(&key, &chosen); err != nil {
		return false
	}
	which := "TRUE" // the Live check's restore names no point: the newest of the placement, the one taken for the publish
	if cond, ok := RestorePointKinds[chosen]; ok {
		which = cond // the owner's Restore button names one (commands.go restore)
	}
	var point string
	tx.Q1(`SELECT coalesce((SELECT output->>'id' FROM ao.effects WHERE kind='restore_point' AND status='done' AND card_id=$1 AND starts_with(key,$2) AND `+which+` ORDER BY ended_at DESC, started_at DESC LIMIT 1),'')`,
		[]any{c.ID, fmt.Sprintf("restore:%s:card:%s:p%d:", c.Slug, c.UID, c.Placement)}, &point)
	if point == "" || e.d.Connector == nil {
		tx.X(`UPDATE ao.effects SET status='failed', ended_at=now() WHERE key=$1`, key)
		e.block(tx, c, "INFRA", "There is no restore point of this placement to restore, or no connector is wired. Nothing was restored.")
		return true
	}
	slug := c.Slug
	c.ask = &call{
		bound: e.connectorBound(tx, c, 2), // manifest, restore
		do: func(ctx context.Context) (any, error) {
			if code, err := e.codeProfile(ctx, slug); err != nil {
				return nil, err
			} else if code {
				return restoreAnswer{Detail: "a code project's main changes only by a merge, and the code host keeps every merge: undo it with a revert merge request there"}, nil
			}
			var out restoreAnswer
			err := e.callConnector(ctx, slug, "restore", map[string]any{"id": point}, &out)
			return out, err
		},
		apply: func(x Tx, c *card, res any, err error) error {
			if err != nil {
				return err // the attempt is counted; three failures Block the card with the reason
			}
			out := res.(restoreAnswer)
			if !out.OK {
				x.X(`UPDATE ao.effects SET status='failed', output=coalesce(output,'{}'::jsonb)||$2::jsonb, ended_at=now() WHERE key=$1`, key, mustJSON(map[string]any{"detail": out.Detail, "ran": out.Ran})) // the chosen point stays: Re-run asks for the same one
				// ran: it ran on the target (its check after it differs, or it stopped part way), so the words must not say nothing was restored; the rule (Blocked, Re-run) is the same
				if out.Ran {
					e.block(x, c, "INFRA", "The restore of point "+point+" ran on the target but did not end clean: "+sentence(out.Detail)+". The target may be restored in whole or in part; look at it. Re-run restores the same point again.")
				} else {
					e.block(x, c, "INFRA", "The connector refused to restore point "+point+": "+sentence(out.Detail)+". Nothing was restored. Fix it, then Re-run.")
				}
				return nil
			}
			x.X(`UPDATE ao.effects SET status='done', output=coalesce(output,'{}'::jsonb)||$2::jsonb, ended_at=now() WHERE key=$1`, key, mustJSON(map[string]any{"id": point}))
			x.X(`UPDATE ao.cards SET restore_key=NULL WHERE id=$1`, c.ID) // asked and answered: no request is left
			undone := "the change of the publish is undone"
			if chosen == "start" {
				undone = "everything this card wrote on the target is undone"
			}
			e.hist(x, 0, "restore", "restore.done", c, 0, "restored restore point "+point)
			e.block(x, c, "OWNER", "Restored to restore point "+point+": "+undone+". The card stays Blocked; move it where it should go.")
			return nil
		},
	}
	return true
}

// merging is what a code project's publish comes to: the card's merge request and the connector's merge answer, with the CI it was judged on.
type merging struct {
	MR struct {
		Number int64  `json:"number"`
		URL    string `json:"url"`
	}
	Merge struct {
		Result string   `json:"result"` // merged, needs_owner, ci_not_green, pending, refused or base_moved (pkg/connector code.go)
		URL    string   `json:"url"`
		SHA    string   `json:"sha"`
		Detail string   `json:"detail"`
		CI     *ciState `json:"ci"`
	}
	head  string      // the head pushed at this visit
	base  string      // the commit of main this look brought in, "" if none
	moved [][2]string // as ciLook.moved
	clean bool        // as ciLook.clean
	steps []judgeStep
}

// mergeRequest is the outside half of a code project's publish: the card's merge request (opened once), then the merge of exactly the judged commit, which the connector does only when
// the request's CI is green.
func (e *eng) mergeRequest(ctx context.Context, slug, cardKey, title, head string) (merging, error) {
	var m merging
	if err := e.callConnector(ctx, slug, "mr_open", map[string]any{"card": cardKey, "title": cardKey + ": " + title}, &m.MR); err != nil {
		return m, fmt.Errorf("mr_open: %v", err)
	}
	if err := e.callConnector(ctx, slug, "merge", map[string]any{"card": cardKey, "sha": head}, &m.Merge); err != nil {
		return m, fmt.Errorf("merge: %v", err)
	}
	return m, nil
}

// afterMerge records a code project's publish (design 4.6 rules, the code host's facts): the CI result as the card's ci_run evidence, then
//
//	merged        the publish is done; the workflow goes on (the owner's notice, if one was sent, is resolved)
//	needs_owner   the request changes a fence path, so only the owner may merge it, in the code host (R17); one Inbox notice with the link, and the card looks again until it is merged
//	ci_not_green  the CI is still running: the card looks again (the webhook wakes it sooner). A failed or cancelled CI never gets here (codePublish)
//	pending       the host has not finished checking whether the request can be merged (Forgejo does it after a push): the card looks again, with the connector's words
//	base_moved    main moved: the branch is brought up to date at the next look and waits for its checks, never Blocked
//	refused       Blocked with the host's words, nothing merged
func (e *eng) afterMerge(x Tx, c *card, g *graph.Graph, n *graph.Node, key string, m merging) error {
	mg, owner := m.Merge, "merge:"+key
	if ci := mg.CI; ci != nil && ci.State == "success" && ci.SHA != "" { // once per head
		e.greenEvidence(x, c, *ci, mg.URL)
	}
	e.broughtUp(x, c, m.head, m.base, m.moved, m.clean)
	recheck := func(detail string) error {
		x.X(`UPDATE ao.effects SET output=(coalesce(output,'{}')-'unseen')||$2 WHERE key=$1`, key, mustJSON(map[string]any{"head": m.head}))
		e.recheck(x, c, detail)
		return nil
	}
	if err := e.resolve(x, noticeKey(key), "the checks have answered"); err != nil {
		return err
	}
	switch mg.Result {
	case "merged":
		e.noteUnjudged(x, c, n, key, m)
		x.X(`UPDATE ao.effects SET output=$2 WHERE key=$1`, key, mustJSON(map[string]any{"url": mg.URL, "sha": mg.SHA}))
		if err := e.resolve(x, owner, "merged"); err != nil {
			return err
		}
		return e.afterPublish(x, c, g, n, key, "merged "+mg.URL+": "+mg.Detail)
	case "base_moved":
		e.baseMoved(x, c, key, "main moved on: the card's branch is brought up to date and waits for its checks")
		return nil
	case "head_moved":
		e.baseMoved(x, c, key, "the card's branch moved on before the merge: it is read and judged again")
		return nil
	case "needs_owner":
		e.stepAside(x, c, key)
		if e.d.Notify != nil {
			if _, err := e.d.Notify.Inbox(x.ctx, x.Tx, contract.InboxItem{Key: owner, Kind: "notice", Card: c.ID, From: contract.ActorID(e.sys), GateNode: n.ID,
				Title: "Merge " + c.key() + " in the code host", Sub: mg.URL, Body: mg.Detail + "\n\nThe card goes on by itself once it is merged."}); err != nil {
				return err
			}
		}
		return recheck("Waiting for the owner to merge " + mg.URL + " in the code host: it changes a fence path")
	case "ci_not_green":
		why := mg.Detail
		if mg.CI != nil && mg.CI.Detail != "" {
			why = mg.CI.Detail
		}
		return recheck("Waiting for the checks of " + mg.URL + " to pass. " + why)
	case "pending":
		return recheck(mg.Detail)
	}
	x.X(`UPDATE ao.effects SET status='failed', output=$2, ended_at=now() WHERE key=$1`, key, mustJSON(map[string]any{"url": mg.URL, "detail": mg.Detail}))
	e.wakeQueue(x, c)
	e.block(x, c, "INFRA", "The code host refused the merge of "+mg.URL+": "+sentence(mg.Detail)+". Nothing was merged. Fix it, then Re-run.")
	return nil
}

// sentence is a connector's words without their closing full stop: the engine's own sentence goes on after them and ends the stop it needs, once ("main.. Nothing" never reaches a card).
func sentence(s string) string { return strings.TrimRight(strings.TrimSpace(s), ".") }
