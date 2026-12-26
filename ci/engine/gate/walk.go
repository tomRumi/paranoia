package gate

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"

	"agent_orchestrator/ci/engine/rules"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// Action is one step of a random walk, as data: the walk can be replayed from a list of actions, and a failing list can be shrunk, without the random generator.
// Every action is a no-op when it does not apply to the cards as they are (a finish for a card that runs nothing), in the engine and in the model alike.
type Action struct {
	Kind string
	Card int // index of the card (not its id)
	A, B int // parameters, per kind
	C, D int
}

func (a Action) String() string {
	return fmt.Sprintf("%s(card=%d a=%d b=%d c=%d d=%d)", a.Kind, a.Card, a.A, a.B, a.C, a.D)
}

// the exits a run can end with: the exit table of design 4.5 and the ways a harness lies
type exitKind struct {
	Name     string
	Code     int
	Verdict  string // "*" = the verdict this node reports on the golden path
	NoResult bool
	Empty    bool
	OOM      bool
}

var exitKinds = []exitKind{
	{"ok, the expected verdict", 0, "*", false, false, false},
	{"ok, verdict bug", 0, "bug", false, false, false},
	{"ok, verdict send_back", 0, "send_back", false, false, false},
	{"ok, verdict fail", 0, "fail", false, false, false},
	{"ok, verdict escalate", 0, "escalate", false, false, false},
	{"ok, verdict could_not_finish", 0, "could_not_finish", false, false, false},
	{"ok, verdict nonsense", 0, "banana", false, false, false},
	{"exit 0, no result", 0, "", true, false, false},
	{"exit 0, result without verdict", 0, "", false, true, false},
	{"exit 15 (cap)", 15, "", true, false, false},
	{"exit 2 (contract)", 2, "", true, false, false},
	{"exit 10 (session)", 10, "", true, false, false},
	{"exit 11 (auth)", 11, "", true, false, false},
	{"exit 12 (rate limit)", 12, "", true, false, false},
	{"exit 13 (harness crash)", 13, "", true, false, false},
	{"exit 137 (killed from outside)", 137, "", true, false, false},
	{"exit 143 (stopped, no cancel)", 143, "", true, false, false},
	{"exit 137 OOM", 137, "", true, false, true},
	{"exit 124", 124, "", true, false, false},
	{"exit 99 (not in the table)", 99, "", true, false, false},
}

var advances = []time.Duration{31 * time.Second, 6 * time.Minute, 50 * time.Minute, 3 * time.Hour, 721 * time.Hour}

// Walker runs actions against the engine and the model and compares them after every one.
type Walker struct {
	W     *World
	M     *M
	G     *rules.Graph
	Cards []int64 // card ids, by index
	Cov   *Coverage
	Step  int
	Log   []string // the actions executed, for the failure report
	armed map[int]int
}

func NewWalker(w *World, g *rules.Graph, cov *Coverage, wip, maxAgents, rounds int) *Walker {
	return &Walker{W: w, M: newModel(g, wip, maxAgents, rounds), G: g, Cov: cov, armed: map[int]int{}}
}

func (k *Walker) who(sender int) (Who, string, bool) {
	switch sender % 8 {
	case 0, 1, 2, 3:
		return k.W.AsOwner(), "owner", true
	case 4:
		return k.W.AsMember(), "", false
	case 5:
		return Who{"", false, k.W.Member}, "", false
	default:
		roles := []string{"deputy-owner", "architect", "engineer", "reviewer", "tester"}
		r := roles[(sender/8)%len(roles)]
		return Who{r, false, k.W.Member}, r, false
	}
}

func (k *Walker) card(a Action) (*mc, int64, bool) {
	if len(k.Cards) == 0 {
		return nil, 0, false
	}
	i := a.Card % len(k.Cards)
	if i < 0 {
		i += len(k.Cards)
	}
	return k.M.cards[i], k.Cards[i], true
}

// Do executes one action in both worlds and compares. It returns a description of the first difference, or "".
func (k *Walker) Do(a Action) string {
	k.Step++
	k.Log = append(k.Log, a.String())
	k.W.HoldTime()
	before := k.snapshot()
	diff := k.do(a)
	if diff != "" {
		return diff
	}
	k.W.HoldTime()
	k.W.Settle()
	k.M.settle()
	if k.W.Clock != k.M.clock {
		return fmt.Sprintf("the clocks drifted: world %s, model %s", k.W.Clock, k.M.clock)
	}
	for _, c := range k.M.cards { // failures that no tick used (the command started none) are void in both
		c.failN = 0
	}
	k.W.clearFail()
	if d := k.compare(); d != "" {
		return d
	}
	if vs := k.W.Check(); len(vs) > 0 {
		return "invariant: " + vs[0].String()
	}
	if dp := k.W.CN.DoublePublished(); len(dp) > 0 {
		return fmt.Sprintf("the connector published twice for %v", dp)
	}
	k.Cov.observe(k, before, a)
	return ""
}

func (w *World) clearFail() {
	w.mu.Lock()
	w.failAt = map[int64]*failure{}
	w.mu.Unlock()
}

type snap struct{ node, state string }

func (k *Walker) snapshot() []snap {
	var o []snap
	for _, c := range k.M.cards {
		o = append(o, snap{c.node, c.state})
	}
	return o
}

func (k *Walker) do(a Action) string {
	w, m, g := k.W, k.M, k.G
	switch a.Kind {
	case "new":
		if len(k.Cards) >= 6 {
			return ""
		}
		id := w.NewCard(fmt.Sprintf("walk-%d", len(k.Cards)+1))
		k.Cards = append(k.Cards, id)
		m.addCard(id)
	case "move", "gate", "cancel", "rerun", "decide":
		return k.command(a)
	case "finish":
		mc, id, ok := k.card(a)
		if !ok || mc.state != "running" || mc.live == nil || mc.live.exit != nil || mc.live.gone {
			return ""
		}
		x := exitKinds[a.A%len(exitKinds)]
		node := mc.node
		// evidence: the golden path gives the next gate what it asks for; the walk sometimes gives less
		items := evidenceAfter[node]
		give := items
		switch a.B % 4 {
		case 1:
			give = nil
		case 2:
			if len(items) > 0 {
				give = items[:len(items)-1]
			}
		}
		for _, it := range give {
			w.GiveEvidence(id, it)
			mc.give(it)
		}
		verdict := x.Verdict
		if verdict == "*" {
			verdict = verdictAt[node]
		}
		res := ""
		if !x.NoResult {
			res = fmt.Sprintf(`{"verdict":%q,"summary":"fake"}`, verdict)
		}
		if n := k.armed[mc.idx]; n > 0 { // the collect tick is the next tick of this card: it fails n times
			mc.failN = n
			w.FailNext(id, "before_commit", n)
			delete(k.armed, mc.idx)
		}
		if !w.Finish(id, fakes.Exit{Code: x.Code, Result: res, OOM: x.OOM}) {
			return "the model has a running container for card " + fmt.Sprint(id) + " and the world has none"
		}
		m.finishRun(mc, mexit{code: x.Code, verdict: verdict, empty: x.Empty, oom: x.OOM})
	case "kill":
		mc, id, ok := k.card(a)
		if !ok || mc.state != "running" || mc.live == nil || mc.live.exit != nil || mc.live.gone {
			return ""
		}
		if !w.FL.Kill(w.RunOf(id)) {
			return "kill: the world has no container for a card the model runs"
		}
		w.Poll(id)
		m.finishRun(mc, mexit{code: 137})
	case "vanish":
		mc, id, ok := k.card(a)
		if !ok || mc.state != "running" || mc.live == nil || mc.live.exit != nil || mc.live.gone {
			return ""
		}
		w.FL.Vanish(w.RunOf(id))
		w.Poll(id)
		m.vanishRun(mc)
	case "advance":
		d := advances[a.A%len(advances)]
		w.Advance(d)
		m.advance(d)
	case "restart":
		w.Restart()
	case "sweep":
		engine.Sweep(w.Ctx, w.Eng)
	case "connector":
		faults := []string{"", "unverified", "refuse", "unknown"}
		f := faults[a.A%len(faults)]
		m.cfault = f
		w.CN.Unverified, w.CN.PublishRefuse, w.CN.Unknown = f == "unverified", f == "refuse", f == "unknown"
	case "pause":
		m.paused = !m.paused
		v := "false"
		if m.paused {
			v = "true"
		}
		w.X(`UPDATE ao.settings SET value=$1::jsonb WHERE key='paused'`, v)
	case "evidence":
		mc, id, ok := k.card(a)
		if !ok {
			return ""
		}
		items := []string{EvToolCall, EvReport, EvScreenshot, EvDiff, EvStep}
		it := items[a.A%len(items)]
		w.GiveEvidence(id, it)
		mc.give(it)
	case "inject":
		mc, _, ok := k.card(a)
		if !ok {
			return ""
		}
		k.armed[mc.idx] = 1 + a.A%3
	case "grade": // the owner clears every grade of the card (A=0: as an edit of a criterion does) or passes them all (A=1), on the card page. A Done card is left alone.
		mc, id, ok := k.card(a)
		if !ok || mc.state == "done" {
			return ""
		}
		if a.A%2 == 0 {
			w.X(`UPDATE ao.card_criteria SET passed=NULL, set_by=NULL, set_at=NULL WHERE card=$1`, id)
		} else {
			w.X(`UPDATE ao.card_criteria SET passed=true, set_by='walk', set_at=now() WHERE card=$1`, id)
		}
		mc.ungraded = a.A%2 == 0
	case "giveup":
		mc, id, ok := k.card(a)
		if !ok || mc.state != "running" {
			return ""
		}
		w.Poll(id)
		for i := 0; i < 3; i++ {
			w.X(`UPDATE ao.cards SET attempts=attempts+1, claimed_until=now()+interval '12 seconds', last_error='attempt in progress' WHERE id=$1`, id)
			w.Advance(15 * time.Second)
			m.advance(15 * time.Second)
		}
		m.gaveUp(mc)
	}
	_ = g
	return ""
}

// command executes a command action: the rules say whether it should be allowed; the model applies it when it is.
func (k *Walker) command(a Action) string {
	w, m, g := k.W, k.M, k.G
	mc, id, ok := k.card(a)
	if !ok {
		return ""
	}
	who, role, decider := k.who(a.B)
	pos := m.position(mc)
	pos.Deciding = mc.decision
	pos.Restoring = w.Int(`SELECT count(*) FROM ao.cards WHERE id=$1 AND restore_key IS NOT NULL`, id) > 0 // the connector's answer ends it, at a moment the model does not follow
	var cell rules.Cell
	var cmd contract.Command
	switch a.Kind {
	case "move":
		cols := g.Columns()
		to := cols[a.A%len(cols)]
		reason := ""
		if a.C%2 == 1 {
			reason = "walk"
		}
		cell = rules.Cell{Pos: pos, Kind: "move", Role: role, Decider: decider, To: to, Reason: reason}
		cmd = contract.Command{Kind: "move", Card: id, ToStage: to, Reason: reason}
	case "gate":
		kind := []string{"approve", "send_back"}[a.A%2]
		node, place := mc.node, mc.placement
		switch a.C % 4 {
		case 1:
			node = "n99"
		case 2:
			place++
		}
		reason := ""
		if kind == "send_back" && a.D%3 != 0 {
			reason = "walk"
		}
		cell = rules.Cell{Pos: pos, Kind: kind, Role: role, Decider: decider, Reason: reason, SeesNode: node, SeesPlace: place}
		cmd = contract.Command{Kind: kind, Card: id, Node: node, Placement: place, Reason: reason}
	case "cancel":
		cell = rules.Cell{Pos: pos, Kind: "cancel", Role: role, Decider: decider}
		cmd = contract.Command{Kind: "cancel", Card: id}
	case "rerun":
		node := mc.node
		if a.C%4 == 1 {
			node = "n99"
		}
		reason := ""
		if a.C%4 != 2 {
			reason = "walk"
		}
		cell = rules.Cell{Pos: pos, Kind: "rerun", Role: role, Decider: decider, SeesNode: node, Reason: reason}
		cmd = contract.Command{Kind: "rerun", Card: id, Node: node, Reason: reason}
	case "decide":
		item := w.Int(`SELECT coalesce((SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open' ORDER BY id DESC LIMIT 1),0)`, id)
		opts := map[string][]string{"rounds": {"continue", "stop"}, "publish": {"mark done", "publish again"}, "livecheck": {"restore", "keep"}}[mc.decisionKind]
		if len(opts) == 0 {
			opts = []string{"continue", "stop"}
		}
		opt := opts[a.A%2]
		expect := decider && mc.state == "blocked" && mc.decision && item != 0
		if mc.decision != (item != 0) {
			return fmt.Sprintf("card %d: the model says a question is %v, the Inbox has item %d", id, mc.decision, item)
		}
		_, err := w.Cmd(who, contract.Command{Kind: "decide", Card: id, Item: int64(item), Option: opt})
		if (err == nil) != expect {
			return fmt.Sprintf("decide %s on card %d as %s: the engine answered %v, the model expected permit=%v", opt, id, role, err, expect)
		}
		k.Cov.command("decide", expect, nil)
		if expect {
			m.cmdDecide(mc, opt)
		}
		return ""
	}
	cell.Asked = role == "deputy-owner" && a.B%2 == 1 // from the byte already drawn: half of the deputy-owner's commands are on the owner's typed word
	cell.Run = rules.Run{NoOrder: true, OutsideOrder: true}
	cmd.Asked = cell.Asked
	exp := g.Expect(cell)
	if n := k.armed[mc.idx]; n > 0 && exp.Permit { // failures are armed for a command the rules allow (a refused one starts no tick)
		mc.failN = n
		w.FailNext(id, "before_commit", n)
		delete(k.armed, mc.idx)
	}
	_, err := w.Cmd(who, cmd)
	if (err == nil) != exp.Permit {
		return fmt.Sprintf("%s as %s on card %d (%s): the rules say permit=%v %v, the engine answered %v", a, role, id, mc, exp.Permit, exp.Rules, err)
	}
	k.Cov.command(a.Kind, exp.Permit, exp.Rules)
	if !exp.Permit {
		return ""
	}
	switch a.Kind {
	case "move":
		m.moveTo(mc, cell.To)
	case "gate":
		if cell.Kind == "approve" {
			m.cmdApprove(mc)
		} else {
			m.cmdSendBack(mc)
		}
	case "cancel":
		m.cmdCancel(mc)
	case "rerun":
		m.cmdRerun(mc)
	}
	return ""
}

// compare the model with the database, card by card.
func (k *Walker) compare() string {
	w, m := k.W, k.M
	var diffs []string
	for i, c := range m.cards {
		id := k.Cards[i]
		v := w.View(id)
		wantNode, wantStage, wantState := c.node, c.stage, c.state
		d := func(f string, a ...any) { diffs = append(diffs, fmt.Sprintf("card %d: ", id)+fmt.Sprintf(f, a...)) }
		if v.State != wantState {
			d("state: engine %q, model %q (engine %s | model %s)", v.State, wantState, v, c)
			continue
		}
		if v.Node != wantNode {
			d("node: engine %q, model %q (%s | %s)", v.Node, wantNode, v, c)
		}
		if v.Stage != wantStage {
			d("stage: engine %q, model %q (%s | %s)", v.Stage, wantStage, v, c)
		}
		if v.Wip != c.wip {
			d("wip_held: engine %v, model %v (%s | %s)", v.Wip, c.wip, v, c)
		}
		if v.Placement != c.placement {
			d("placement: engine %d, model %d", v.Placement, c.placement)
		}
		if wantState == "blocked" {
			if v.Tag != c.tag {
				d("blocked tag: engine %q, model %q (%s)", v.Tag, c.tag, v)
			}
			if v.BlockedFrom != c.blockedIn {
				d("blocked in: engine %q, model %q", v.BlockedFrom, c.blockedIn)
			}
		}
		var er map[string]int
		json.Unmarshal([]byte(v.Rounds), &er)
		for key, n := range er {
			if n != c.rounds[key] {
				d("rounds[%s]: engine %d, model %d", key, n, c.rounds[key])
			}
		}
		for key, n := range c.rounds {
			if n != 0 && er[key] != n {
				d("rounds[%s]: engine %d, model %d", key, er[key], n)
			}
		}
		// the live run
		var live []string
		rows, _ := w.Pool.Query(w.Ctx, `SELECT node_id||'#'||attempt FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running')`, id)
		for rows.Next() {
			var s string
			rows.Scan(&s)
			live = append(live, s)
		}
		rows.Close()
		want := ""
		if c.live != nil {
			want = fmt.Sprintf("%s#%d", c.live.node, c.live.attempt)
		}
		if got := strings.Join(live, ","); got != want {
			d("live run: engine %q, model %q (%s)", got, want, v)
		}
		open := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, id)
		wantOpen := 0
		if wantState == "waiting_gate" {
			wantOpen = 1
		}
		if open != wantOpen {
			d("open approval items: engine %d, model %d", open, wantOpen)
		}
		q := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting'`, id)
		wq := 0
		if c.decision {
			wq = 1
		}
		if q != wq {
			d("waiting engine Decisions: engine %d, model %d", q, wq)
		}
	}
	if len(diffs) == 0 {
		return ""
	}
	return strings.Join(diffs, "\n   ")
}

// ---- generating actions ------------------------------------------------------------------------------------------

// Gen draws the next action. The weights lean on the interesting parts of the flow: finishing runs and deciding at gates move cards along, the rest breaks things.
func Gen(r *rand.Rand, k *Walker) Action {
	n := len(k.Cards)
	card := 0
	if n > 0 {
		card = r.Intn(n)
	}
	// steering: prefer cards that can do something
	pick := func(pred func(*mc) bool) int {
		var cand []int
		for i, c := range k.M.cards {
			if pred(c) {
				cand = append(cand, i)
			}
		}
		if len(cand) == 0 {
			return card
		}
		return cand[r.Intn(len(cand))]
	}
	roll := r.Intn(100)
	sender := r.Intn(64)
	// steering: more than half of the steps push a card the way the flow wants (so cards reach the deep nodes), the rest break things
	if n >= 3 && r.Intn(100) < 55 {
		if a, ok := progress(r, k, n); ok {
			return a
		}
	}
	switch {
	case n < 3 && roll < 40, n == 0:
		return Action{Kind: "new"}
	case roll < 9 && n < 6:
		return Action{Kind: "new"}
	case roll < 30: // finish a run
		return Action{Kind: "finish", Card: pick(func(c *mc) bool { return c.state == "running" }), A: weightedExit(r), B: r.Intn(8)}
	case roll < 42: // decide at a gate
		return Action{Kind: "gate", Card: pick(func(c *mc) bool { return c.state == "waiting_gate" }), A: weightedGate(r), B: weightedSender(r), C: weightedStale(r), D: r.Intn(6)}
	case roll < 58:
		return Action{Kind: "move", Card: pick(func(c *mc) bool { return true }), A: r.Intn(8), B: weightedSender(r), C: r.Intn(4)}
	case roll < 62:
		return Action{Kind: "gate", Card: card, A: r.Intn(2), B: sender, C: r.Intn(4), D: r.Intn(6)}
	case roll < 66:
		return Action{Kind: "cancel", Card: pick(func(c *mc) bool { return c.live != nil }), B: weightedSender(r)}
	case roll < 72:
		return Action{Kind: "rerun", Card: pick(func(c *mc) bool { return c.state == "blocked" }), B: weightedSender(r), C: r.Intn(5)}
	case roll < 75:
		return Action{Kind: "decide", Card: pick(func(c *mc) bool { return c.decision }), A: r.Intn(2), B: weightedSender(r)}
	case roll < 78:
		return Action{Kind: "advance", A: weightedAdvance(r)}
	case roll < 80:
		return Action{Kind: "restart"}
	case roll < 82:
		return Action{Kind: "kill", Card: pick(func(c *mc) bool { return c.state == "running" })}
	case roll < 83:
		return Action{Kind: "vanish", Card: pick(func(c *mc) bool { return c.state == "running" })}
	case roll < 85:
		return Action{Kind: "evidence", Card: card, A: r.Intn(5)}
	case roll < 87:
		return Action{Kind: "connector", A: r.Intn(4)}
	case roll < 88:
		return Action{Kind: "pause"}
	case roll < 90:
		return Action{Kind: "sweep"}
	case roll < 94:
		return Action{Kind: "inject", Card: card, A: r.Intn(3)}
	case roll < 95:
		return Action{Kind: "giveup", Card: pick(func(c *mc) bool { return c.state == "running" })}
	case roll < 97:
		return Action{Kind: "grade", Card: card, A: r.Intn(2)}
	}
	return Action{Kind: "finish", Card: pick(func(c *mc) bool { return c.state == "running" }), A: 0, B: 0}
}

// progress: one step that moves a card along: finish its run as the flow expects, approve at its gate, bring it out of Blocked, place it.
func progress(r *rand.Rand, k *Walker, n int) (Action, bool) {
	var running, waiting, blocked, idle, deciding []int
	for i, c := range k.M.cards {
		switch {
		case c.state == "running":
			running = append(running, i)
		case c.state == "waiting_gate":
			waiting = append(waiting, i)
		case c.state == "blocked":
			blocked = append(blocked, i)
			if c.decision {
				deciding = append(deciding, i)
			}
		case c.state == "idle":
			idle = append(idle, i)
		}
	}
	pickOf := func(l []int) int { return l[r.Intn(len(l))] }
	x := r.Intn(100)
	switch {
	case x < 30 && len(deciding) > 0: // the engine's own question is open on a card: the owner answers it (without this `decide` was met 0 times in 10,000 steps)
		return Action{Kind: "decide", Card: pickOf(deciding), A: r.Intn(2), B: 0}, true
	case x < 50 && len(running) > 0:
		a := 0
		if r.Intn(100) < 12 {
			a = r.Intn(len(exitKinds))
		}
		b := 0
		if r.Intn(100) < 8 {
			b = 1 + r.Intn(3)
		}
		return Action{Kind: "finish", Card: pickOf(running), A: a, B: b}, true
	case x < 75 && len(waiting) > 0:
		if i := pickOf(waiting); k.M.cards[i].ungraded { // it waits for the grades in front of Done: the owner passes them
			return Action{Kind: "grade", Card: i, A: 1}, true
		}
		ap := 0
		if r.Intn(100) < 20 { // rounds run out only after several send-backs at one gate
			ap = 1
		}
		return Action{Kind: "gate", Card: pickOf(waiting), A: ap, B: 0, C: 0, D: 1 + r.Intn(5)}, true
	case x < 88 && len(blocked) > 0:
		if r.Intn(100) < 75 {
			return Action{Kind: "rerun", Card: pickOf(blocked), B: 0}, true
		}
		return Action{Kind: "move", Card: pickOf(blocked), A: r.Intn(8), B: 0, C: 1}, true
	case len(idle) > 0:
		return Action{Kind: "move", Card: pickOf(idle), A: 1, B: 0}, true
	}
	return Action{}, false
}

func weightedExit(r *rand.Rand) int {
	if r.Intn(100) < 55 {
		return 0
	}
	return r.Intn(len(exitKinds))
}
func weightedGate(r *rand.Rand) int {
	if r.Intn(100) < 70 {
		return 0
	}
	return 1
}
func weightedSender(r *rand.Rand) int {
	if r.Intn(100) < 65 {
		return 0
	}
	return r.Intn(64)
}
func weightedStale(r *rand.Rand) int {
	if r.Intn(100) < 85 {
		return 0
	}
	return 1 + r.Intn(3)
}
func weightedAdvance(r *rand.Rand) int {
	x := r.Intn(100)
	switch {
	case x < 55:
		return 0
	case x < 75:
		return 1
	case x < 90:
		return 2
	case x < 98:
		return 3
	}
	return 4
}

// ---- coverage ------------------------------------------------------------------------------------------------------

// Coverage counts every node x state a card reached, every move from one node to another, the exits that ended runs, and every command (permitted and refused, with the rules that refused).
type Coverage struct {
	Edges     map[string]int
	NodeState map[string]int
	Moves     map[string]int
	Cmds      map[string]int
	RuleHits  map[string]int
	Exits     map[string]int
	Actions   map[string]int
	Steps     int
}

func NewCoverage() *Coverage {
	return &Coverage{Edges: map[string]int{}, NodeState: map[string]int{}, Moves: map[string]int{}, Cmds: map[string]int{}, RuleHits: map[string]int{}, Exits: map[string]int{}, Actions: map[string]int{}}
}

func (c *Coverage) Add(o *Coverage) {
	for _, p := range [][2]map[string]int{{c.Edges, o.Edges}, {c.NodeState, o.NodeState}, {c.Moves, o.Moves}, {c.Cmds, o.Cmds}, {c.RuleHits, o.RuleHits}, {c.Exits, o.Exits}, {c.Actions, o.Actions}} {
		for k, v := range p[1] {
			p[0][k] += v
		}
	}
	c.Steps += o.Steps
}

func (c *Coverage) command(kind string, permit bool, rs []string) {
	w := "refused"
	if permit {
		w = "permitted"
	}
	c.Cmds[kind+" "+w]++
	for _, r := range rs {
		c.RuleHits[r]++
	}
}

// fromModel adds what the model's ticks passed through: transient states (a card is only at rest in some of them) and every edge.
func (c *Coverage) fromModel(m *M) {
	for k, v := range m.edges {
		c.Edges[k] += v
	}
	for k, v := range m.visits {
		c.NodeState[k] += v
	}
}

func (c *Coverage) observe(k *Walker, before []snap, a Action) {
	c.Steps++
	c.Actions[a.Kind]++
	for i, mc := range k.M.cards {
		c.NodeState[mc.node+"/"+mc.state]++
		if i < len(before) && (before[i].node != mc.node || before[i].state != mc.state) {
			c.Moves[fmt.Sprintf("%s/%s -> %s/%s", before[i].node, before[i].state, mc.node, mc.state)]++
		}
	}
	if a.Kind == "finish" {
		c.Exits[exitKinds[a.A%len(exitKinds)].Name]++
	}
}

// Gaps lists what the graph offers and the walk never did: node x state pairs, graph edges, exit kinds.
func (c *Coverage) Gaps(g *rules.Graph) []string {
	var gaps []string
	for _, n := range g.NodeList() {
		var states []string
		nn, _ := g.N(n.ID)
		switch n.Type {
		case "stage":
			if nn.Kind == "done" {
				states = []string{"done", "waiting_gate"}
			} else {
				states = []string{"blocked"}
				if nn.WIP {
					states = append(states, "waiting_wip")
				}
			}
		case "agent":
			states = []string{"running", "waiting_slot", "waiting_infra", "waiting_provider", "blocked"}
		case "gate":
			if n.Gate == "agent" {
				states = []string{"blocked", "waiting_gate"}
				if n.Consumes == "" {
					states = append(states, "running", "waiting_slot", "waiting_infra", "waiting_provider")
				}
			} else {
				states = []string{"waiting_gate", "blocked"}
			}
		case "condition", "connector":
			states = []string{"blocked"}
		default:
			continue
		}
		for _, s := range states {
			if c.NodeState[n.ID+"/"+s] == 0 {
				gaps = append(gaps, fmt.Sprintf("never reached: node %s (%s) in state %s", n.ID, n.Type, s))
			}
		}
	}
	for _, e := range g.Edges {
		if e.Kind == "policy" {
			continue
		}
		if c.Edges[e.From+"->"+e.To] == 0 {
			gaps = append(gaps, fmt.Sprintf("edge never taken: %s -> %s (%s%s)", e.From, e.To, e.Kind, map[bool]string{true: ", loop"}[e.Loop]))
		}
	}
	for _, x := range exitKinds {
		if c.Exits[x.Name] == 0 {
			gaps = append(gaps, "exit never used: "+x.Name)
		}
	}
	sort.Strings(gaps)
	return gaps
}

// Report prints the coverage.
func (c *Coverage) Report(g *rules.Graph) string {
	var b strings.Builder
	fmt.Fprintf(&b, "WALK COVERAGE: %d steps\n", c.Steps)
	keys := func(m map[string]int) []string {
		var o []string
		for k := range m {
			o = append(o, k)
		}
		sort.Strings(o)
		return o
	}
	b.WriteString("actions:")
	for _, k := range keys(c.Actions) {
		fmt.Fprintf(&b, " %s=%d", k, c.Actions[k])
	}
	b.WriteString("\ncommands:")
	for _, k := range keys(c.Cmds) {
		fmt.Fprintf(&b, " [%s]=%d", k, c.Cmds[k])
	}
	b.WriteString("\nrefusing rules:")
	for _, k := range keys(c.RuleHits) {
		fmt.Fprintf(&b, " %s=%d", k, c.RuleHits[k])
	}
	b.WriteString("\nexits:")
	for _, k := range keys(c.Exits) {
		fmt.Fprintf(&b, " [%s]=%d", k, c.Exits[k])
	}
	b.WriteString("\nnode/state reached:\n")
	for _, k := range keys(c.NodeState) {
		fmt.Fprintf(&b, "  %-24s %d\n", k, c.NodeState[k])
	}
	b.WriteString("transitions taken:\n")
	for _, k := range keys(c.Moves) {
		fmt.Fprintf(&b, "  %-40s %d\n", k, c.Moves[k])
	}
	gaps := c.Gaps(g)
	fmt.Fprintf(&b, "GAPS (%d), not reached (information, not a failure):\n", len(gaps))
	for _, x := range gaps {
		fmt.Fprintf(&b, "  %s\n", x)
	}
	return b.String()
}
