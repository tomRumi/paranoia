package engine

// The tick of a card on a Checks step (PAR-293). Its checks look at the card at the same time; nothing about them is stored beside the runs and the history, so what each one
// is gets read anew at every tick: its latest run of this placement and round, after the last run that wrote, on the newest commit a check of the round was given.
// Each tick serves one check (start it, launch it, or look at its container) and ends by settling the card: a state while something is under way, one decision when nothing is.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

// History actions of a check's run.
const (
	checkOpen     = "check.open"      // the check ended with no result; the summary says why. A Re-run after it starts the check again.
	checkWait     = "check.wait"      // a provider is busy: after.until is when the check is tried again
	checkNotReady = "check.not_ready" // the run could not start: after.until, the same
)

// waiting is what e.wait would have written on the card, kept for the tick that settles a Checks step.
type cantStart struct {
	why string
	fix *ready.Fix
}

type waiting struct {
	state, detail string
	d             time.Duration
}

type checkState int

const (
	checkToStart checkState = iota + 1
	checkStarting
	checkRunning
	checkAsking      // its question to the owner is open
	checkResearching // it waits for the researcher
	checkPassed
	checkFault
	checkEscalated
	checkNoResult // ends the step Blocked unless it is run again
)

type checkRun struct {
	liveRun
	Status, Head, Verdict, Summary string
}

type stepCheck struct {
	n         *graph.Node
	state     checkState
	run       checkRun  // its latest run of this round, zero when it has none
	why       string    // of checkNoResult
	title     string    // of checkAsking: the question
	notBefore time.Time // of checkToStart
	fix       ready.Fix // of checkNoResult, when a page fixes it
	tag       string    // of checkNoResult: the Blocked tag an agent step would get; "" is AGENT
	builder   bool      // of checkNoResult: its agent built on the card, which a Re-run does not change
}

type checksNow struct {
	list []*stepCheck
	head string // the commit the verdicts of this round are about; "" while no run has one
}

func (s *checksNow) count(states ...checkState) int {
	n := 0
	for _, k := range s.list {
		if slices.Contains(states, k.state) {
			n++
		}
	}
	return n
}

// checksTicks says whether a card on a Checks step in this state is this tick's. Waiting for the researcher is researchTick's; a gate answer is the owner's.
func checksTicks(state string) bool {
	switch state {
	case "ready", "starting", "running", "waiting_slot", "waiting_infra", "waiting_provider", "waiting_wip":
		return true
	}
	return false
}

func (e *eng) checkStepTick(ctx context.Context, tx Tx, c *card, g *graph.Graph, step *graph.Node) error {
	if !e.takeStagePlace(tx, c, g, step) {
		return nil
	}
	s := e.readChecks(ctx, tx, c, g, step)
	for _, k := range s.list { // a live check on an older commit than the round's newest is ended and run again; no retry is spent
		if (k.state == checkStarting || k.state == checkRunning) && k.run.Head != "" && k.run.Head != s.head {
			e.endRun(tx, k.run.ID, k.run.Name, "stopped", "", "the branch moved", nil)
			e.hist(tx, 0, "run", "run.superseded", c, k.run.ID, fmt.Sprintf("%s's check is run again: the branch moved", k.run.Agent))
			k.state = checkToStart
		}
	}
	first, done, err := e.startChecks(ctx, tx, c, g, step, s)
	if done || err != nil {
		return err
	}
	var live []*stepCheck
	for _, k := range s.list {
		if k.state == checkStarting || k.state == checkRunning {
			live = append(live, k)
		}
	}
	if len(live) == 0 {
		return e.settleChecks(ctx, tx, c, g, step, first, false)
	}
	v, _ := e.turns.Load(c.ID)
	turn, _ := v.(int)
	e.turns.Store(c.ID, turn+1)
	k := live[turn%len(live)]
	more := (turn+1)%len(live) != 0
	if k.state == checkStarting {
		var ids []string
		for _, o := range s.list {
			ids = append(ids, o.n.ID)
		}
		c.beside = true
		e.launchTick(tx, c, k.n.ID, ids)
		c.beside = false
	} else {
		r := e.currentRun(tx, c, k.n.ID)
		c.ask = &call{
			do: func(ctx context.Context) (any, error) { return e.lookAt(ctx, c, r) },
			apply: func(x Tx, c *card, res any, err error) error {
				l, _ := res.(look)
				return e.applyOutcome(x, c, g, k.n, r, l, err)
			},
		}
	}
	if ask := c.ask; ask != nil { // what the call brings back is applied to this check alone, then the step is settled again
		apply := ask.apply
		ask.apply = func(x Tx, c *card, res any, err error) error {
			c.beside = true
			aerr := apply(x, c, res, err)
			c.beside = false
			if aerr != nil || c.State == "blocked" || c.Node != step.ID {
				return aerr
			}
			return e.settleChecks(x.ctx, x, c, g, step, c.waited, more)
		}
		return nil
	}
	return e.settleChecks(ctx, tx, c, g, step, first, more)
}

// startChecks starts the checks that are due. done says the tick is over (a start is under way, or the card was blocked or moved); else first is what holds a start back.
func (e *eng) startChecks(ctx context.Context, tx Tx, c *card, g *graph.Graph, step *graph.Node, s *checksNow) (first *waiting, done bool, err error) {
	if s.count(checkStarting) > 0 { // one start at a time, so the runs are prepared in the order they are made
		return nil, false, nil
	}
	for _, k := range s.list {
		if k.state != checkToStart || k.notBefore.After(time.Now()) {
			continue
		}
		c.beside, c.waited, c.State = true, nil, "ready"
		err := e.startRun(ctx, tx, c, g, k.n, runPlan{kind: "step", agent: k.n.Cfg.Agent, mode: k.n.Cfg.Mode})
		c.beside = false
		if cant := c.cant; cant != nil && err == nil {
			c.cant = nil
			e.checkRow(tx, c, 0, checkOpen, cant.why, openAfter("INFRA", cant.fix, map[string]string{"at": checkMark(c, k)}))
			continue
		}
		if err != nil || c.State == "blocked" || c.Node != step.ID {
			return nil, true, err
		}
		if c.State == "starting" {
			return nil, true, e.settleChecks(ctx, tx, c, g, step, nil, true)
		}
		if first == nil { // a hold of one check's provider does not keep the others from starting
			first = c.waited
		}
	}
	return first, false, nil
}

// notLive counts, beside the running and ended checks, those that are neither; w is why one could not start.
func notLive(pending, asking int, w *waiting) (words string) {
	if pending > 0 {
		words = fmt.Sprintf(", %d to start", pending)
		if w != nil {
			words += ": " + w.detail
		}
	}
	if asking > 0 {
		words += fmt.Sprintf(", %d waiting for an answer", asking)
	}
	return words
}

// settleChecks writes what the card is, from all its checks: under way, waiting, or (when none is live, to start, asking or researching) the one decision of the step. soon
// says another check is owed a tick at once.
func (e *eng) settleChecks(ctx context.Context, tx Tx, c *card, g *graph.Graph, step *graph.Node, w *waiting, soon bool) error {
	s := e.readChecks(ctx, tx, c, g, step)
	running, starting := s.count(checkRunning), s.count(checkStarting)
	pending, asking, researching := s.count(checkToStart), s.count(checkAsking), s.count(checkResearching)
	ended := s.count(checkPassed, checkFault, checkEscalated, checkNoResult)
	words := fmt.Sprintf("Checks: %d running, %d ended", running+starting, ended)
	put := func(state, detail string, d time.Duration) {
		tx.X(`UPDATE ao.cards SET state=$2, state_detail=$3, due_at=now()+$4::interval,
			waiting_since=CASE WHEN $2 LIKE 'waiting%' THEN coalesce(waiting_since, now()) END, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID, state, detail, secs(d))
		c.State = state
	}
	after := e.cfg.RunPoll
	if soon {
		after = 0
	}
	if running+starting > 0 {
		state := "running"
		if running == 0 {
			state = "starting"
		}
		put(state, words+notLive(pending, asking+researching, w), after)
		return nil
	}
	if researching > 0 {
		e.closeLostResearch(tx, c)
		after = 30 * time.Second
	}
	if pending > 0 {
		var until time.Time
		for _, k := range s.list {
			if k.state == checkToStart {
				if !k.notBefore.After(time.Now()) {
					until = time.Time{}
					break
				}
				if until.IsZero() || k.notBefore.Before(until) {
					until = k.notBefore
				}
			}
		}
		switch {
		case asking+researching > 0: // an open question lasts only while the card is running or waits for the owner (the database archives it otherwise)
			d := 30 * time.Second
			if w == nil && until.IsZero() {
				d = 0
			}
			if w != nil {
				words += ", " + w.detail
			}
			put("running", words, d)
		case w != nil:
			put(w.state, w.detail, w.d)
		case !until.IsZero():
			put("waiting_provider", words+", trying again at "+until.Format("15:04"), time.Until(until))
		default:
			put("ready", words, 0)
		}
		return nil
	}
	if researching > 0 {
		put("running", words+", waits for the researcher", after)
		return nil
	}
	if asking > 0 {
		var title string
		for _, k := range s.list {
			if k.state == checkAsking {
				title = k.title
				break
			}
		}
		tx.X(`UPDATE ao.cards SET state='waiting_owner', state_detail=$2, waiting_since=coalesce(waiting_since, now()), due_at=NULL WHERE id=$1`, c.ID, "Waiting for you: "+title)
		c.State = "waiting_owner"
		e.setAside(tx, c)
		return nil
	}
	return e.decideChecks(ctx, tx, c, g, step, s)
}

// decideChecks is the one decision of a Checks step whose checks have all ended: a check with no result stops the card, else any fault sends it back once with every
// report, else any escalation asks the owner once, else it goes on.
func (e *eng) decideChecks(ctx context.Context, tx Tx, c *card, g *graph.Graph, step *graph.Node, s *checksNow) error {
	e.turns.Delete(c.ID)
	var open []*stepCheck
	var faults, rest []string
	escalated := false
	for _, k := range s.list {
		report := fmt.Sprintf("%s (%s, R-%d) %s: %s", k.n.Cfg.Name, k.n.Cfg.Agent, k.run.ID, k.run.Verdict, k.run.Summary)
		switch k.state {
		case checkNoResult:
			open = append(open, k)
		case checkFault:
			faults = append(faults, report)
		case checkEscalated:
			escalated = true
			rest = append(rest, report)
		case checkPassed:
			rest = append(rest, report)
		}
	}
	switch {
	case len(s.list) == 0:
		e.block(tx, c, "AGENT", fmt.Sprintf("Step %q has no check for this card.", step.Cfg.Name))
	case len(open) > 0:
		e.blockOnChecks(tx, c, step, open, len(s.list))
	case len(faults) > 0:
		why := fmt.Sprintf("%d of %d checks found a fault.\n\n%s", len(faults), len(s.list), strings.Join(append(faults, rest...), "\n\n"))
		return e.doSendBack(tx, c, g, step, 0, why, 0) // whole: each report has its own limit, and a shared one drops the last
	case escalated:
		return e.ownerGate(tx, c, g, step)
	default:
		return e.approve(tx, c, g, step, 0, "every check passed", 0)
	}
	return nil
}

// blockRank orders the open checks of a step: the block takes the tag and the page of the first of the highest rank. A missing program comes first, so the card is run
// again on a new image and the image is asked for, as at an agent step.
func blockRank(k *stepCheck) int {
	switch {
	case k.tag == "INFRA" && strings.HasPrefix(k.why, store.MissingProgramBlock):
		return 3
	case k.tag == "OWNER":
		return 2
	case k.tag == "INFRA":
		return 1
	}
	return 0
}

// blockOnChecks stops the card on the checks that have no result.
func (e *eng) blockOnChecks(tx Tx, c *card, step *graph.Node, open []*stepCheck, total int) {
	lead := open[0]
	for _, k := range open {
		if blockRank(k) > blockRank(lead) {
			lead = k
		}
	}
	missing := blockRank(lead) == 3
	var words []string
	builders := 0
	for _, k := range open {
		why := ": " + sentenceEnd(k.why)
		if missing && k == lead {
			why = "."
		}
		words = append(words, fmt.Sprintf("%s (%s)%s", k.n.Cfg.Name, k.n.Cfg.Agent, why))
		if k.builder {
			builders++
		}
	}
	hint := "Press Re-run: only these run again."
	const other = "move the card to the Backlog and place it again with another agent on that check, or without the check where the workflow allows it."
	switch builders {
	case 0:
	case len(open):
		hint = "Re-run cannot help: " + other
	default:
		hint += " For a check by the builder Re-run cannot help: " + other
	}
	msg := fmt.Sprintf("%s: %d of %d checks ended without a result. %s %s", step.Cfg.Name, len(open), total, strings.Join(words, " "), hint)
	if missing { // the words a project run knows a missing program by come first
		msg = lead.why + " " + msg
	}
	tag := lead.tag
	if tag == "" {
		tag = "AGENT"
	}
	e.block(tx, c, tag, msg)
	fix := lead.fix
	for _, k := range open {
		if fix.Href == "" && tag != "INFRA" {
			fix = k.fix
		}
	}
	if fix.Href != "" {
		e.blockedFix(tx, c, fix)
	}
}

// escalation is what the owner is asked when checks escalated: every one of them and its reason, and the run of the last one.
func (e *eng) escalation(tx Tx, c *card, g *graph.Graph, step *graph.Node) (json.RawMessage, int64) {
	s := e.readChecks(tx.ctx, tx, c, g, step)
	var why []string
	var run int64
	for _, k := range s.list {
		if k.state == checkEscalated {
			why = append(why, fmt.Sprintf("%s (%s) escalated: %s", k.n.Cfg.Name, k.n.Cfg.Agent, sentenceEnd(k.run.Summary)))
			run = max(run, k.run.ID)
		}
	}
	if len(why) == 0 {
		return nil, 0
	}
	d := UndecidedGate(g, step, c.Title, store.OwnerName(tx.ctx, tx.Tx))
	d.Why = strings.Join(why, "\n\n") // whole, as in the send-back
	out, _ := json.Marshal(d)
	return out, run
}

func (e *eng) checkRow(tx Tx, c *card, run int64, action, summary string, after map[string]string) {
	var a any
	if after != nil {
		a, _ = json.Marshal(after)
	}
	tx.X(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary,after) VALUES ($1,'run',$2,$3,$4,nullif($5::bigint,0),$6,$7)`, e.sys, action, c.Project, c.ID, run, summary, a)
}

// openAfter is what a check.open row keeps beside its words: the tag, the page that fixes it, and for a check that could not start the mark it holds for (checkMark).
func openAfter(tag string, fix *ready.Fix, a map[string]string) map[string]string {
	if a == nil {
		a = map[string]string{}
	}
	a["tag"] = tag
	if fix != nil {
		a["href"], a["label"] = fix.Href, fix.Label
	}
	return a
}

// checkMark is the check's place in the workflow run: placement, round and its latest run there. A row for a start that did not happen holds only while all three stand.
func checkMark(c *card, k *stepCheck) string {
	return CheckMark(c.Placement, k.n.ID, fmt.Sprintf("g%d", c.totalRounds()), k.run.ID)
}

// CheckMark names one check at one point of a card; the card page reads a refused start by it.
func CheckMark(placement int, node, round string, run int64) string {
	return fmt.Sprintf("p%d:%s:%s:r%d", placement, node, round, run)
}

// followCheck is follow for a check's run: it records what the ending was and leaves the card to settleChecks.
func (e *eng) followCheck(tx Tx, c *card, n *graph.Node, r *liveRun, o outcome) {
	retry := func() bool {
		if o.then == thenRetry && e.retryLeft(tx, c, r, n) {
			e.hist(tx, 0, "run", "run.retry", c, r.ID, o.note)
			return true
		}
		return false
	}
	switch o.then {
	case thenRetry, thenBlock:
		if !retry() {
			e.checkRow(tx, c, r.ID, checkOpen, o.why, openAfter(o.tag, o.fix, nil))
		}
	case thenNudge:
		if e.nudgeLeft(tx, c, r.Key) {
			e.histNudge(tx, c, r.ID, "ended its turn with no result submitted, asking once", "")
		} else {
			e.checkRow(tx, c, r.ID, checkOpen, strings.Replace(o.why, "(no verdict).", "(no verdict), though it was asked once to submit one.", 1), nil)
		}
	case thenWait:
		now := time.Now()
		d := time.Duration(setting(tx, "backoff_minutes", 5)) * time.Minute
		why := fmt.Sprintf("Provider waiting: %s. %s", r.Provider, o.why)
		if o.hold != nil {
			d, why = holdLook(*o.hold, now), o.hold.Words(now)
		}
		e.checkRow(tx, c, r.ID, checkWait, strings.TrimSpace(why), map[string]string{"until": now.Add(d).Format(time.RFC3339)})
	case thenPark:
		e.hist(tx, 0, "run", "run.parked", c, r.ID, r.Agent+" asked the owner")
	case thenResearch:
		e.hist(tx, 0, "run", "run.parked", c, r.ID, r.Agent+" waits for the researcher")
	case thenAdvance:
		e.hist(tx, 0, "run", "run.finished", c, r.ID, fmt.Sprintf("%s finished: %s", r.Agent, o.verdict))
	}
}

// notReadyAt is notReady for the launch at hand: on a Checks step the finding is one check's, and the others go on.
func (e *eng) notReadyAt(x Tx, c *card, l *launching, rep ready.Report) {
	if g := e.cardGraph(x.ctx, x, c); g.ChecksStepOf(l.spec.Node) == nil {
		e.notReady(x, c, l, rep)
		return
	}
	var words []string
	provider, retry := "", time.Duration(0)
	for _, p := range rep.Problems {
		words = append(words, p.Text)
		if p.Class == ready.Environment && p.Provider != "" && provider == "" {
			provider, retry = p.Provider, p.RetryIn
		}
	}
	why := strings.Join(words, " ")
	e.endRun(x, l.runID, l.spec.Name, "failed", "INFRA", why, nil)
	if rep.Worst() == ready.Configuration {
		e.checkRow(x, c, l.runID, checkOpen, why, openAfter("INFRA", rep.FixOf(), nil))
		return
	}
	if n, age := e.notReadyStreak(x, c, l.runID); n >= NotReadyBlockAfter && age >= e.cfg.NotReadyBlockSpan && provider == "" {
		e.checkRow(x, c, l.runID, checkOpen, fmt.Sprintf("it could not start %d times in a row. %s", n, sentenceEnd(why)), openAfter("INFRA", rep.FixOf(), nil))
		return
	}
	switch {
	case provider == "":
		retry = e.readyPause(x, c, l.runID)
	case retry <= 0:
		retry = time.Duration(setting(x, "backoff_minutes", 5)) * time.Minute
	}
	e.checkRow(x, c, l.runID, checkNotReady, why, map[string]string{"until": time.Now().Add(retry).Format(time.RFC3339)})
}

// onChecks says whether the card stands on a Checks step.
func (e *eng) onChecks(ctx context.Context, tx Tx, c *card) bool {
	if c.WFV == 0 || c.Node == "" {
		return false
	}
	n := e.cardGraph(ctx, tx, c).Node(c.Node)
	return n != nil && n.Type == graph.Checks
}

// asked says whether the question's run has ended its turn, so an answer can be given. On a Checks step that is the run's own state: the card may be running its other checks.
func (e *eng) asked(tx Tx, c *card, item int64, beside bool) bool {
	if !beside {
		return c.State == "waiting_owner"
	}
	var parked bool
	tx.Q1(`SELECT EXISTS (SELECT 1 FROM ao.inbox_items i JOIN ao.runs r ON r.id=i.run_id WHERE i.id=$1 AND r.status='parked')`, []any{item}, &parked)
	return parked
}

// afterAnswer makes the card go on. A card on a Checks step stays running, or waits for its place: in any other state the database would archive the other checks' open questions.
func (e *eng) afterAnswer(tx Tx, c *card, beside bool) {
	state := "ready"
	if beside {
		state = "running"
		if g := e.graphFor(tx.ctx, tx, c.WFV); !c.WipHeld && limited(g, g.StageOf(c.Node)) {
			state = "waiting_wip"
		}
	}
	tx.X(`UPDATE ao.cards SET state=$2, state_detail='', due_at=now(), waiting_since=NULL, attempts=0, claimed_until=NULL, last_error=NULL WHERE id=$1`, c.ID, state)
}
