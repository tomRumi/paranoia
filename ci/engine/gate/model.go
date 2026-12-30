package gate

import (
	"fmt"
	"sort"
	"time"

	"agent_orchestrator/ci/engine/rules"
)

// The reference model of EG3: a second, small statement of what the engine does, written from the design (4.3 transitions, 4.4 gates, 4.5 the exit table, 4.7 slots and
// WIP, 4.9 commands) and kept apart from pkg/engine: it shares no code with it, only the graph file's JSON through ci/engine/rules. It is a tick simulator on purpose: the
// order in which two waiting cards get a WIP place or a slot is part of the behaviour, and it is decided tick by tick.
//
// What the model does NOT decide: whether a command is allowed. That is the rules package's job (the same independent statement as the move table).

// Seconds, as the design states them.
const (
	retryPause   = 2 * time.Second  // design 4.5, exit table: node.retries are retried after a short pause
	waitRecheck  = 30 * time.Second // design 4.7: waiting_slot and waiting_wip re-check every 30 s
	providerWait = 5 * time.Minute  // seeded backoff_minutes (design 4.5, exit 12)
	maxAttempts  = 3                // design 4.1 G1
)

type mrun struct {
	node    string
	attempt int
	series  string // (placement, node, round): the runs node.retries is counted over
	kind    string // step or gate_review
	seq     int    // the card's run number: its n-th run, whatever the placement (the real run ids order the same way)
	exit    *mexit // nil = the container still runs
	gone    bool   // removed behind the engine's back
}

type mexit struct {
	code    int
	verdict string // "" with code 0 = no result
	empty   bool   // result.json without a verdict
	oom     bool
}

type mc struct {
	idx   int
	id    int64
	key   int // creation order
	node  string
	state string
	stage string

	blockedIn, tag string
	wip            bool
	back           bool // gave its place back to wait for a person: goes first for the next (PAR-320)
	rounds         map[string]int
	placement      int
	passed         map[string]bool
	made           map[string]int  // runs created per (placement, node, round)
	nudged         map[string]bool // series that were asked once to submit a result (E8)
	retried        map[string]int  // retries made per (placement, node, round): node.retries counts these, not runs (design 4.5)
	live           *mrun
	waitSince      int
	due            time.Duration     // simulated time a timed wait ends; <= clock means due
	timed          bool              // state has a timer (waiting_infra, waiting_provider, waiting_slot/wip re-check)
	woken          bool              // a slot or WIP event made it due now
	polled         bool              // the card's run is looked at in the next ticks
	short          bool              // a retry pause or a lease of a failed attempt, shorter than 15 s
	ev             map[string][]mev  // evidence item -> the rows given, each tied to the run it was given to (as the broker writes them)
	runSeq         int               // runs the card has had
	runPl          []int             // the placement of each of them
	runNode        []string          // the step of each of them
	runAgent       []string          // the agent of each of them (a gate's review run is its approver's)
	okRun          map[string]int    // node -> the card's run number of its latest ok run in this placement
	lastV          map[string]string // node -> verdict of the latest ok run in this placement
	decision       bool              // a waiting engine Decision (rounds exceeded, publish state unknown, Live check failed)
	decisionNode   string
	decisionKind   string        // rounds, publish, livecheck: the buttons it has
	lastRP         time.Duration // simulated time of the card's newest restore point,
	lastRPPl       int           // and the placement it belongs to
	gateSeq        int
	ungraded       bool            // an acceptance criterion of the card is not passed (the walk's "grade" clears or passes them): it cannot be Done, it waits for the owner at the Done node
	rp             map[string]bool // restore points taken, by key
	again          map[string]int  // publish again chosen by the owner, by the visit's key
	pub            map[string]string
	failing        int // consecutive failed attempts
	failN          int // injected failures still armed for the next attempts
}

// mev is one evidence row: the placement and the run it belongs to.
type mev struct {
	placement, run int
	node           string
}

// M is the model of one project.
type M struct {
	g        *rules.Graph
	cards    []*mc
	clock    time.Duration
	seq      int
	wipLimit int
	maxAg    int
	rounds   int
	paused   bool
	cfault   string // "", unverified, refuse, unknown
	Log      []string
	edges    map[string]int // every edge the model followed: "from->to"
	visits   map[string]int // every node x state a tick found a card in
}

func newModel(g *rules.Graph, wip, maxAgents, rounds int) *M {
	return &M{g: g, wipLimit: wip, maxAg: maxAgents, rounds: rounds, edges: map[string]int{}, visits: map[string]int{}}
}

func (m *M) addCard(id int64) *mc {
	m.seq++
	c := &mc{idx: len(m.cards), id: id, key: m.seq, state: "idle", stage: m.g.Implicit["backlog"].Key, rounds: map[string]int{}, passed: map[string]bool{}, made: map[string]int{}, retried: map[string]int{}, nudged: map[string]bool{},
		ev: map[string][]mev{}, okRun: map[string]int{}, lastV: map[string]string{}, rp: map[string]bool{}, pub: map[string]string{}, again: map[string]int{}}
	m.cards = append(m.cards, c)
	return c
}

func (m *M) logf(f string, a ...any) { m.Log = append(m.Log, fmt.Sprintf(f, a...)) }

func (c *mc) total() int {
	n := 0
	for _, v := range c.rounds {
		n += v
	}
	return n
}

func (c *mc) sortKey() int {
	if c.waitSince > 0 {
		return c.waitSince
	}
	return c.key
}

func (m *M) held() int {
	n := 0
	for _, c := range m.cards {
		if c.wip {
			n++
		}
	}
	return n
}

func (m *M) slots() int {
	n := 0
	for _, c := range m.cards {
		if c.live != nil {
			n++
		}
	}
	return n
}

func (m *M) wakeWip() {
	for _, c := range m.cards {
		if c.state == "waiting_wip" {
			c.woken = true
		}
	}
}

func (m *M) wakeSlots() {
	for _, c := range m.cards {
		if c.state == "waiting_slot" {
			c.woken = true
		}
	}
}

// park: a card that waits for a person holds no place.
func (m *M) park(c *mc) {
	c.back = c.back || c.wip
	c.wip = false
	m.wakeWip()
}

func (m *M) leaveWip(c *mc) {
	if c.wip || c.back {
		c.wip, c.back = false, false
		m.wakeWip()
	}
}

// take takes the place of a stage with a limit, or makes the card wait for one. A card that waited for a person goes before every card that has not started.
func (m *M) take(c *mc) bool {
	if c.wip {
		return true
	}
	ahead := 0
	for _, x := range m.cards {
		if x != c && !c.back && x.back && (x.state == "waiting_wip" || x.state == "ready") {
			ahead++
		}
	}
	if m.held()+ahead >= m.wipLimit {
		m.beginWait(c, "waiting_wip", waitRecheck)
		return false
	}
	if c.state == "waiting_wip" {
		c.state, c.waitSince, c.timed = "ready", 0, false
	}
	c.wip, c.back = true, false
	return true
}

func (m *M) takeStage(c *mc, n rules.Node) bool {
	st, ok := m.g.StageNode(m.g.StageOf(n.ID))
	return !ok || !st.WIP || m.take(c)
}

// endRun frees the slot of a card's live run (any reason).
func (m *M) endRun(c *mc) {
	if c.live != nil {
		c.live = nil
		m.wakeSlots()
	}
}

// ---- positions as the rules see them ------------------------------------------------------------------------

func (m *M) column(c *mc) string {
	switch c.state {
	case "idle":
		return m.g.Implicit["backlog"].Key
	case "blocked":
		return m.g.Implicit["blocked"].Key
	}
	return c.stage
}

func (m *M) position(c *mc) rules.Position {
	p := rules.Position{Column: m.column(c), Node: c.node, Waiting: c.state == "waiting_gate", LiveRun: c.live != nil, BlockedIn: c.blockedIn, Placement: c.placement, Passed: map[string]bool{}}
	for k, v := range c.passed {
		p.Passed[k] = v
	}
	return p
}

// voidGates: an approval is void when the card (re)enters a stage at or before the gate's stage (design 4.4 / slices/1-state.md R6).
func (m *M) voidGates(c *mc, stage string) {
	for gate, st := range m.g.GateNodes() {
		if m.g.Idx(st) >= m.g.Idx(stage) {
			delete(c.passed, gate)
		}
	}
}

// ---- the clock -----------------------------------------------------------------------------------------------

// advance lets time pass: running cards are polled (the 1 s poll), timers that ran out make their cards due.
func (m *M) advance(d time.Duration) {
	m.clock += d
	for _, c := range m.cards {
		if c.state == "running" {
			c.polled = true
		}
	}
}

func (m *M) dueNow(c *mc) bool {
	if c.short {
		return false
	}
	switch c.state {
	case "ready":
		return true
	case "running":
		return c.polled
	case "waiting_slot", "waiting_wip":
		return c.woken || m.clock >= c.due
	case "waiting_infra", "waiting_provider":
		return m.clock >= c.due
	}
	return false
}

// settle is what the walk's Settle does: tick until nothing is due; while a short timer is pending, let 15 s pass and go on.
func (m *M) settle() {
	for round := 0; round < 40; round++ {
		for steps := 0; ; steps++ {
			if steps > 5000 {
				panic("model: did not settle")
			}
			var pick *mc
			for _, c := range m.cards {
				if !m.dueNow(c) {
					continue
				}
				if pick == nil || c.sortKey() < pick.sortKey() || (c.sortKey() == pick.sortKey() && c.idx < pick.idx) {
					pick = c
				}
			}
			if pick == nil {
				break
			}
			m.tick(pick)
		}
		short := false
		for _, c := range m.cards {
			if c.short {
				short = true
				c.short = false
			}
		}
		if !short {
			return
		}
		m.advance(15 * time.Second)
	}
	panic("model: short timers did not run out")
}

// ---- the tick ------------------------------------------------------------------------------------------------

func (m *M) tick(c *mc) {
	wasPolled, wasWoken := c.polled, c.woken
	if m.failTick(c, &c.failN) { // a failed attempt changes nothing but the counter: the card is due again when the lease of the attempt has run out
		c.polled, c.woken = wasPolled, wasWoken
		return
	}
	c.woken = false
	c.polled = false
	n, ok := m.g.N(c.node)
	if !ok {
		panic("model: card at unknown node " + c.node)
	}
	m.visits[c.node+"/"+c.state]++
	switch n.Type {
	case "stage":
		m.stageTick(c, n)
	case "agent":
		if c.state == "running" {
			m.collect(c, n)
		} else {
			m.agentTick(c, n)
		}
	case "gate":
		m.gateTick(c, n)
	case "condition":
		m.conditionTick(c, n)
	case "connector":
		m.connectorTick(c, n)
	default:
		panic("model: node type " + n.Type)
	}
}

func (m *M) enter(c *mc, to string) {
	m.edges[c.node+"->"+to]++
	switch to {
	case "@blocked":
		m.block(c, "OWNER")
		return
	case "@backlog":
		m.toBacklog(c)
		return
	}
	n, _ := m.g.N(to)
	c.node, c.state = to, "ready"
	c.waitSince = 0
	c.timed = false
	if st := m.g.StageOf(to); st != "" {
		c.stage = st
		if sn, ok := m.g.StageNode(st); ok && !sn.WIP {
			c.back = false
		}
	}
	if n.Type == "gate" {
		c.gateSeq++
	}
}

func (m *M) block(c *mc, tag string) {
	m.endRun(c)
	c.state, c.tag, c.blockedIn = "blocked", tag, c.stage
	c.waitSince = 0
	c.timed = false
	m.park(c)
}

func (m *M) toBacklog(c *mc) {
	m.endRun(c)
	c.state, c.node, c.stage = "idle", "", m.g.Implicit["backlog"].Key
	c.wip, c.back = false, false
	m.wakeWip()
	c.waitSince, c.timed, c.tag, c.blockedIn = 0, false, "", ""
}

func (m *M) next(c *mc, from string) {
	e, ok := m.g.EdgeOf(from, "next")
	if !ok {
		panic("model: no next edge at " + from)
	}
	m.enter(c, e.To)
}

// follow takes a counted edge: a round is counted; past the project's cap the card needs a person (design 4.4 step 7).
func (m *M) follow(c *mc, e rules.Edge) {
	if e.To == "@blocked" && e.Decision == "restore" { // the Live check failed: restore or keep
		m.edges[c.node+"->"+e.To]++
		m.block(c, "OWNER")
		c.decision, c.decisionNode, c.decisionKind = true, e.From, "livecheck"
		return
	}
	if e.Counted() {
		c.rounds[e.From]++
		if m.rounds > 0 && c.rounds[e.From] > m.rounds { // Review rounds empty (0): no limit
			m.block(c, "OWNER")
			c.decision, c.decisionNode, c.decisionKind = true, e.From, "rounds"
			return
		}
	}
	m.enter(c, e.To)
}

func (m *M) stageTick(c *mc, n rules.Node) {
	if n.Kind == "done" {
		m.leaveWip(c)
		if c.ungraded { // the owner's wait for the grades (fn-must M2): an owner wait like a gate's, one Inbox item, no timer; his Approve makes the card look again
			c.state, c.stage, c.waitSince, c.timed = "waiting_gate", n.Key, 0, false
			c.gateSeq++
			m.park(c)
			return
		}
		c.state, c.stage, c.waitSince, c.timed = "done", n.Key, 0, false
		return
	}
	c.stage = n.Key
	m.voidGates(c, n.Key)
	if n.WIP {
		if !m.take(c) {
			return
		}
	} else {
		m.leaveWip(c)
	}
	m.next(c, n.ID)
}

// ---- agents ---------------------------------------------------------------------------------------------------

func (m *M) restorePoint(c *mc, key string) bool {
	if c.rp[key] {
		return true
	}
	if m.cfault == "unverified" {
		m.block(c, "INFRA")
		return false
	}
	c.rp[key] = true
	c.lastRP, c.lastRPPl = m.clock, c.placement
	return true
}

// freshRestorePoint: the publish needs a point newer than restore_point_max_age_minutes (60); an older one is replaced by another under a key of the publish.
func (m *M) freshRestorePoint(c *mc) bool {
	if c.lastRPPl == c.placement && m.clock-c.lastRP < 60*time.Minute {
		return true
	}
	for i := 0; ; i++ {
		key := fmt.Sprintf("pub|%d|%d|%d|%d|%d", c.placement, c.total(), c.gateSeq, i, 0)
		if !c.rp[key] {
			return m.restorePoint(c, key)
		}
	}
}

// beginWait: every wait keeps the time the card first waited (coalesce(waiting_since, now())): it is the card's place in the queue.
func (m *M) beginWait(c *mc, state string, d time.Duration) {
	c.state = state
	if c.waitSince == 0 {
		m.seq++
		c.waitSince = m.seq
	}
	c.due, c.timed = m.clock+d, true
}

// agentOf is the agent a run at this node belongs to: the agent node's own, the approver for an agent gate's review run.
func agentOf(n rules.Node) string {
	if n.Type == "gate" {
		return n.Approver
	}
	return n.Agent
}

func (m *M) startRun(c *mc, n rules.Node, kind string) {
	if m.paused {
		m.beginWait(c, "waiting_infra", waitRecheck)
		return
	}
	if m.slots() >= m.maxAg {
		m.beginWait(c, "waiting_slot", waitRecheck)
		return
	}
	k := fmt.Sprintf("%d|%s|%d", c.placement, n.ID, c.total())
	c.made[k]++
	c.runSeq++
	c.runPl = append(c.runPl, c.placement)
	c.runNode = append(c.runNode, n.ID)
	c.runAgent = append(c.runAgent, agentOf(n))
	c.live = &mrun{node: n.ID, attempt: c.made[k], series: k, kind: kind, seq: c.runSeq}
	c.state = "running"
	c.waitSince, c.timed = 0, false
}

func (m *M) agentTick(c *mc, n rules.Node) {
	if !m.takeStage(c, n) { // a way back past the stage node, and a card that waited for a person, take the place here
		return
	}
	if n.ID == "n8" { // the node with restore_point: true
		if !m.restorePoint(c, fmt.Sprintf("p%d|%s", c.placement, n.ID)) {
			return
		}
	}
	m.startRun(c, n, "step")
}

// ---- collect --------------------------------------------------------------------------------------------------

func (m *M) collect(c *mc, n rules.Node) {
	r := c.live
	if r == nil {
		panic("model: running card without a run")
	}
	if r.gone {
		c.live = nil
		m.wakeSlots()
		m.block(c, "INFRA")
		return
	}
	if r.exit == nil { // still running: a run has no deadline (the no-progress rule reads the log, which the model's fake runs do not write)
		return
	}
	x := r.exit
	end := func() { m.endRun(c) }
	retries := 0
	if n.Type == "agent" {
		retries = n.Retries
	}
	switch {
	case x.code == 0:
		if x.verdict == "" || x.empty {
			end()
			if !c.nudged[r.series] { // E8: asked once, in the same session, to submit its result (design 5.5): the next run is started after a short pause, no retry is spent
				c.nudged[r.series] = true
				c.state, c.short = "ready", true
				return
			}
			m.block(c, "AGENT")
			return
		}
		if x.verdict == "could_not_finish" {
			end()
			m.block(c, "AGENT")
			return
		}
		end()
		c.lastV[n.ID], c.okRun[n.ID] = x.verdict, r.seq
		if r.kind == "gate_review" {
			m.agentVerdict(c, n, x.verdict, r.seq, r.series)
			return
		}
		m.next(c, n.ID)
	case x.code == 15:
		end()
		m.block(c, "AGENT")
	case x.code == 2 || x.code == 10 || x.code == 11:
		end()
		m.block(c, "INFRA")
	case x.code == 12:
		end()
		m.beginWait(c, "waiting_provider", providerWait)
	case x.code == 13 || ((x.code == 137 || x.code == 143) && !x.oom):
		end()
		if c.retried[r.series] < retries {
			c.retried[r.series]++
			c.state, c.short = "ready", true
			return
		}
		m.block(c, "INFRA")
	case x.code == 137 && x.oom:
		end()
		m.block(c, "INFRA")
	default:
		end()
		m.block(c, "INFRA")
	}
}

func (m *M) agentVerdict(c *mc, n rules.Node, v string, run int, series string) {
	switch v {
	case "approve", "pass":
		if len(m.missing(c, n, run)) > 0 { // the reviewer approved without the evidence it owes in its own run (design 4.4 real-review rule): asked ONCE to do the checks (the same single nudge as a missing result, one budget per series), then refused and the card is Blocked
			if !c.nudged[series] {
				c.nudged[series] = true
				if n.Gate == "agent" && n.Consumes != "" {
					m.enter(c, n.Consumes)
				} else {
					c.state, c.short = "ready", true
				}
				return
			}
			m.block(c, "AGENT")
			return
		}
		m.approve(c, n)
	case "send_back", "bug", "fail":
		m.sendBack(c, n)
	case "escalate":
		m.ownerWait(c, n)
	default:
		m.block(c, "AGENT")
	}
}

func (m *M) approve(c *mc, n rules.Node) {
	c.passed[n.ID] = true
	m.next(c, n.ID)
}

func (m *M) sendBack(c *mc, n rules.Node) {
	e, ok := m.g.EdgeOf(n.ID, "back")
	if !ok {
		m.block(c, "AGENT")
		return
	}
	m.follow(c, e)
}

func (m *M) ownerWait(c *mc, n rules.Node) {
	c.state = "waiting_gate"
	c.waitSince = 0 // an owner gate has no timer: the owner's answer is the only way out (owner, 13 Nov)
	c.timed = false
	m.park(c)
}

// ---- gates ----------------------------------------------------------------------------------------------------

// need is one evidence item a gate asks for. own: it is the reviewer's own (the build gate's own check, the proposal gate's read), judged by the approver's SESSION (the same agent's runs on the card in the approver's placement);
// every other item is judged by the card's current placement,
// and with madeBy by that step's runs only.
type need struct {
	item   string
	own    bool
	madeBy string
}

// needs: the evidence items each gate asks for (the real graph's gates), by the model's item names.
var needs = map[string][]need{
	"n7":  {{EvReport, false, "n6"}, {EvToolCall, true, ""}},
	"n11": {{EvScreenshot, false, ""}, {EvDiff, false, ""}, {EvStep, true, ""}},
	"n15": {{EvReport, false, "n13"}},
}

// give records evidence given to the card: it belongs to the card's latest run, which may be of an older placement; with no run there is nothing to attach it to.
func (c *mc) give(item string) {
	if c.runSeq == 0 {
		return
	}
	e := mev{placement: c.runPl[c.runSeq-1], run: c.runSeq, node: c.runNode[c.runSeq-1]}
	c.ev[item] = append(c.ev[item], e)
}

// sameSession: run a (the evidence's) belongs to the session of run b (the approver's): the same agent, the same placement. Runs are numbered from 1.
func (c *mc) sameSession(a, b int) bool {
	return a >= 1 && b >= 1 && c.runAgent[a-1] == c.runAgent[b-1] && c.runPl[a-1] == c.runPl[b-1]
}

// missing lists the items of the gate that are not there for this approver run (0: none yet, the reviewer's own items are not judged).
func (m *M) missing(c *mc, n rules.Node, approver int) []string {
	var out []string
	for _, nd := range needs[n.ID] {
		if nd.own && approver == 0 {
			continue
		}
		ok := false
		for _, e := range c.ev[nd.item] {
			if (nd.own && c.sameSession(e.run, approver)) || (!nd.own && e.placement == c.placement && (nd.madeBy == "" || e.node == nd.madeBy)) {
				ok = true
			}
		}
		if !ok {
			out = append(out, nd.item)
		}
	}
	return out
}

func (m *M) gateTick(c *mc, n rules.Node) {
	switch c.state {
	case "running":
		m.collect(c, n)
		return
	}
	if n.ID == "n15" { // the publish gate takes its restore point first (design 4.4 step 1)
		if !m.restorePoint(c, fmt.Sprintf("g|%d|%s|%d|%d", c.placement, n.ID, c.total(), c.gateSeq)) {
			return
		}
	}
	approver := 0 // the run an agent gate consumes judges the reviewer's own items
	if n.Gate == "agent" && n.Consumes != "" {
		approver = c.okRun[n.Consumes]
	}
	if len(m.missing(c, n, approver)) > 0 {
		e, ok := m.g.EdgeOf(n.ID, "back")
		if !ok {
			m.block(c, "AGENT")
			return
		}
		m.follow(c, e)
		return
	}
	switch n.Gate {
	case "agent":
		if n.Consumes != "" {
			v, ok := c.lastV[n.Consumes]
			if !ok {
				m.block(c, "AGENT")
				return
			}
			m.agentVerdict(c, n, v, approver, fmt.Sprintf("%d|%s|%d", c.placement, n.Consumes, c.total()))
			return
		}
		if !m.takeStage(c, n) {
			return
		}
		m.startRun(c, n, "gate_review")
	default:
		m.ownerWait(c, n)
	}
}

func (m *M) conditionTick(c *mc, n rules.Node) {
	if !m.takeStage(c, n) {
		return
	}
	if pn, ok := m.publishBefore(n); ok && c.pub[m.pubKey(c)] == "unknown" { // the Live check ran because the publish state was unknown: the card goes back to the connector with the question
		m.enter(c, pn.ID)
		m.block(c, "INFRA")
		c.decision, c.decisionNode, c.decisionKind = true, pn.ID, "publish"
		return
	}
	verdict, newest := "", 0 // the newest result, in this placement, of the steps that lead here
	for _, p := range m.producers(n.ID) {
		if c.okRun[p] > newest {
			verdict, newest = c.lastV[p], c.okRun[p]
		}
	}
	if newest == 0 {
		m.block(c, "AGENT")
		return
	}
	e, ok := m.g.EdgeOf(n.ID, verdict)
	if !ok {
		m.block(c, "AGENT")
		return
	}
	m.follow(c, e)
}

// liveCheckAfter: the read-only agent node the connector leads to (design 4.6: the check that looks when the publish state is unknown).
func (m *M) liveCheckAfter(n rules.Node) (rules.Node, bool) {
	e, ok := m.g.EdgeOf(n.ID, "next")
	if !ok {
		return rules.Node{}, false
	}
	lc, ok := m.g.N(e.To)
	return lc, ok && lc.Type == "agent" && lc.Mode == "ro"
}

// producers are the steps that run an agent nearest before a node: the walk back goes over everything else.
func (m *M) producers(to string) (out []string) {
	seen := map[string]bool{to: true}
	for todo := []string{to}; len(todo) > 0; todo = todo[1:] {
		for _, e := range m.g.Edges {
			if e.To != todo[0] || e.Kind == "policy" || seen[e.From] {
				continue
			}
			seen[e.From] = true
			if n, ok := m.g.N(e.From); ok && (n.Type == "agent" || n.Type == "gate" && n.Gate == "agent" && n.Consumes == "") {
				out = append(out, n.ID)
			} else {
				todo = append(todo, e.From)
			}
		}
	}
	return out
}

// publishBefore: the connector node whose read-only Live check this condition reads.
func (m *M) publishBefore(cond rules.Node) (rules.Node, bool) {
	for _, from := range m.producers(cond.ID) {
		for _, up := range m.g.Edges {
			if up.To == from && up.Kind == "next" {
				if p, ok := m.g.N(up.From); ok && p.Type == "connector" && p.Action == "publish" {
					if lc, ok := m.liveCheckAfter(p); ok && lc.ID == from {
						return p, true
					}
				}
			}
		}
	}
	return rules.Node{}, false
}

// pubKey is the model's effect key of the publish now at the connector node: the visit, and the owner's "publish again" count.
func (m *M) pubKey(c *mc) string {
	key := fmt.Sprintf("%d|%d|%d", c.placement, c.total(), c.gateSeq)
	if a := c.again[key]; a > 0 {
		key += fmt.Sprintf("|again%d", a)
	}
	return key
}

func (m *M) connectorTick(c *mc, n rules.Node) {
	if !m.takeStage(c, n) {
		return
	}
	if n.Action == "checks" { // this model's project is a site: it has no code host to wait for
		m.next(c, n.ID)
		return
	}
	key := m.pubKey(c)
	st, has := c.pub[key]
	if !has { // tick 1: a point newer than the limit, then the effect row, committed before the call
		if !m.freshRestorePoint(c) {
			return
		}
		c.pub[key] = "started"
		return
	}
	if st == "done" {
		m.next(c, n.ID)
		return
	}
	if m.cfault == "unknown" {
		c.pub[key] = "unknown"
		if _, ok := m.liveCheckAfter(n); ok { // the read-only Live check looks first; the question is asked when it has ended (conditionTick)
			m.next(c, n.ID)
			return
		}
		m.block(c, "INFRA")
		c.decision, c.decisionNode, c.decisionKind = true, n.ID, "publish"
		return
	}
	if st == "applied" {
		c.pub[key] = "done"
		m.next(c, n.ID)
		return
	}
	if m.cfault == "refuse" {
		c.pub[key] = "failed"
		m.block(c, "INFRA")
		return
	}
	c.pub[key] = "done"
	m.next(c, n.ID)
}

// connectorWorking says the card still has a second connector tick to make (the model's settle runs it; the walk never stops in between).
func (c *mc) String() string {
	return fmt.Sprintf("card#%d %s@%s stage=%s tag=%s wip=%v rounds=%v p%d", c.id, c.state, c.node, c.stage, c.tag, c.wip, c.rounds, c.placement)
}

func (m *M) sortedCards() []*mc {
	o := append([]*mc(nil), m.cards...)
	sort.Slice(o, func(i, j int) bool { return o[i].idx < o[j].idx })
	return o
}
