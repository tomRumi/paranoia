package gate

import "fmt"

// The model's commands, container events and faults. The rules package says whether a command is allowed; these say what it does when it is.

func (m *M) stageNodeOf(stage string) string {
	n, _ := m.g.StageNode(stage)
	return n.ID
}

// moveTo applies an ALLOWED hand move (design 4.9 move rows).
func (m *M) moveTo(c *mc, to string) {
	backlog, blocked := m.g.Implicit["backlog"].Key, m.g.Implicit["blocked"].Key
	c.decision = false // leaving Blocked by any road closes the question (migration 0005)
	switch {
	case to == backlog:
		m.toBacklog(c)
	case to == blocked:
		m.block(c, "OWNER")
	case c.state == "idle": // place
		c.placement++
		c.state, c.node, c.stage = "ready", m.stageNodeOf(to), to
		c.rounds = map[string]int{}
		c.passed = map[string]bool{}
		c.lastV, c.okRun = map[string]string{}, map[string]int{}
		c.waitSince, c.timed, c.tag, c.blockedIn = 0, false, "", ""
		c.wip, c.back = false, false
		m.voidGates(c, to)
	default: // a jump inside the workflow
		m.endRun(c)
		m.voidGates(c, to)
		c.node, c.state, c.stage = m.stageNodeOf(to), "ready", to
		c.waitSince, c.timed, c.tag, c.blockedIn = 0, false, "", ""
		if sn, ok := m.g.StageNode(to); ok && !sn.WIP {
			c.back = false
		}
	}
}

func (m *M) cmdApprove(c *mc) {
	n, _ := m.g.N(c.node)
	if n.Type == "stage" { // the wait for the grades in front of Done: the card looks again
		m.enter(c, n.ID)
		return
	}
	m.approve(c, n)
}

func (m *M) cmdSendBack(c *mc) {
	n, _ := m.g.N(c.node)
	m.sendBack(c, n)
}

func (m *M) cmdCancel(c *mc) {
	m.endRun(c)
	c.state, c.tag, c.blockedIn = "blocked", "OWNER", c.stage
	c.timed = false
	c.waitSince = 0
	m.park(c)
}

func (m *M) cmdRerun(c *mc) {
	n, _ := m.g.N(c.node)
	c.state, c.tag = "ready", ""
	c.decision = false
	if n.Type == "gate" {
		c.gateSeq++
	}
}

// cmdDecide answers the waiting engine Decision. continue resets the count and follows the edge that was refused (design 4.9).
func (m *M) cmdDecide(c *mc, option string) {
	c.decision = false
	switch option {
	case "stop":
		return
	case "mark done": // the publish is recorded as done, nothing is published; the workflow goes on
		key := fmt.Sprintf("%d|%d|%d", c.placement, c.total(), c.gateSeq)
		if a := c.again[key]; a > 0 {
			key += fmt.Sprintf("|again%d", a)
		}
		c.pub[key] = "done"
		c.state, c.tag, c.blockedIn = "ready", "", ""
		m.next(c, c.decisionNode)
		return
	case "publish again": // a new effect key: the next tick takes a fresh point if needed and writes the new row
		c.again[fmt.Sprintf("%d|%d|%d", c.placement, c.total(), c.gateSeq)]++
		c.state, c.tag, c.blockedIn = "ready", "", ""
		return
	case "keep": // the condition's pass edge
		c.state, c.tag, c.blockedIn = "ready", "", ""
		if e, ok := m.g.EdgeOf(c.decisionNode, "pass"); ok {
			m.follow(c, e)
		}
		return
	case "restore": // the connector restores; the card stays Blocked, saying so
		return
	}
	node := c.decisionNode
	c.rounds["@past"] += c.rounds[node]
	delete(c.rounds, node)
	c.state, c.tag, c.blockedIn = "ready", "", ""
	n, _ := m.g.N(node)
	if n.Type == "gate" {
		if be, ok := m.g.EdgeOf(node, "back"); ok {
			m.follow(c, be)
		}
	}
	// a condition: it routes again from its last result on the next tick (the card is ready at it)
}

// ---- container events --------------------------------------------------------------------------------------

func (m *M) finishRun(c *mc, x mexit) {
	if c.live == nil || c.live.exit != nil || c.live.gone {
		return
	}
	c.live.exit = &x
	c.polled = true
}

func (m *M) vanishRun(c *mc) {
	if c.live == nil || c.live.gone {
		return
	}
	c.live.gone = true
	c.polled = true
}

// ---- faults ------------------------------------------------------------------------------------------------

// gaveUp: the card was claimed three times and never finished a transition (design 4.1 G1): Blocked INFRA, its run lost. Like every ending of a run it frees the
// slot and wakes the waiters (design 4.6; the engine's give-up used to skip the wake-up and is the one Blocked road that goes through block() now).
func (m *M) gaveUp(c *mc) {
	m.endRun(c)
	c.state, c.tag, c.blockedIn = "blocked", "INFRA", c.stage
	c.waitSince, c.timed = 0, false
	c.failing = 0
	m.park(c)
}

// failAttempt: a transition of the card fails (the walk armed it). Returns true when the tick did not happen.
func (m *M) failTick(c *mc, armed *int) bool {
	if c.failing >= maxAttempts {
		m.gaveUp(c)
		return true
	}
	if *armed > 0 {
		*armed--
		c.failing++
		c.short = true
		return true
	}
	c.failing = 0
	return false
}
