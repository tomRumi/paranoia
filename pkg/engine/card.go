package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

type card struct {
	ID        int64
	UID       string
	No        int
	Project   int64
	Title     string
	Stage     string
	WFV       int64
	Placement int
	Node      string
	State     string
	Attempts  int
	WipHeld   bool
	Rounds    map[string]int
	Prefix    string
	Slug      string
	MaxAgents int
	RoundsMax int // the project's Review rounds; 0 when it is empty: no limit
	Active    bool
	Connector *string
	beside    bool       // the tick of a Checks step: a wait is noted in waited and not written
	cant      *cantStart // as beside: why the check at hand cannot start
	waited    *waiting
	GateSeq   int    // how many times the card entered a gate node (migration 0004): part of every outside key of a gate
	BlockedIn string // the stage a blocked card was blocked in ("" when it is not blocked)
	Choice    []byte // ao.cards.step_choice: the steps of its workflow this card leaves out
	ask       *call  // set by a transition that needs an outside call (see call)
	image     string // set while a re-run for a new image writes its row: once per image
	cmd, role string // set while a command acts on the card: every history row it writes names the command and the role (the checker pairs them)
	blockTag  string // set while the block row is written
	back      string // set while the row of a send-back is written: which kind, or "held" when the round limit stops it (pkg/report counts them)
	count     string // beside back: the entry of Rounds the send-back counts in
}

func (c *card) key() string { return fmt.Sprintf("%s-%d", c.Prefix, c.No) }

// gateKey names one visit to a gate: a revisited gate (the card left and came back, or a timed-out gate was re-run) gets new keys, so it asks again.
func (c *card) gateKey(node string) string {
	return fmt.Sprintf("card:%s:p%d:%s:g%d:v%d", c.UID, c.Placement, node, c.totalRounds(), c.GateSeq)
}

// totalRounds is the gate round: how many counted edges the card has taken. It is part of every outside key, so a send-back round gets new keys.
func (c *card) totalRounds() int {
	n := 0
	for _, v := range c.Rounds {
		n += v
	}
	return n
}

// loadCard reads the card and its project in the transaction (the row is locked by the caller).
func (e *eng) loadCard(tx Tx, id int64) *card {
	var c card
	var rounds []byte
	tx.Q1(`SELECT c.id, c.uid::text, c.no, c.project_id, c.title, c.stage_key, coalesce(c.workflow_version_id,0), c.placement_seq,
		coalesce(c.engine_node,''), c.state, c.attempts, c.wip_held, c.rounds,
		p.prefix, p.slug, p.max_agents, coalesce(p.review_rounds,0), p.active, p.connector, c.gate_seq, coalesce(c.blocked_from_stage,''), c.step_choice
		FROM ao.cards c JOIN ao.projects p ON p.id = c.project_id WHERE c.id=$1`, []any{id},
		&c.ID, &c.UID, &c.No, &c.Project, &c.Title, &c.Stage, &c.WFV, &c.Placement, &c.Node, &c.State, &c.Attempts, &c.WipHeld, &rounds,
		&c.Prefix, &c.Slug, &c.MaxAgents, &c.RoundsMax, &c.Active, &c.Connector, &c.GateSeq, &c.BlockedIn, &c.Choice)
	c.Rounds = map[string]int{}
	if len(rounds) > 0 {
		if err := json.Unmarshal(rounds, &c.Rounds); err != nil {
			panic(err)
		}
	}
	return &c
}

// hist writes a history row (append only).
func (e *eng) hist(tx Tx, actor contract.ActorID, kind, action string, c *card, run int64, summary string) {
	a := int64(actor)
	if a == 0 {
		a = e.sys
	}
	var r any
	if run != 0 {
		r = run
	}
	// after: the card's stage when the row is written (the stage key; the time-in-stage view reads it, pkg/store stagestays.go), and the command and role while one acts on it
	m := map[string]string{}
	if c.Stage != "" {
		m["stage"] = c.Stage
	}
	if c.cmd != "" {
		m["cmd"], m["role"] = c.cmd, c.role
	}
	if c.Node != "" { // the step, and the version that names it: the report counts time and send-backs by them (pkg/report)
		m["node"] = c.Node
		if c.WFV != 0 {
			m["wfv"] = strconv.FormatInt(c.WFV, 10)
		}
	}
	if c.image != "" {
		m["image"] = c.image
	}
	if c.blockTag != "" { // a second block at the same step with the same tag stops the deputy-owner (pkg/deputy/runs)
		m["tag"] = c.blockTag
	}
	if c.back != "" {
		m["back"], m["count"] = c.back, c.count
	}
	var after any
	if len(m) > 0 {
		b, _ := json.Marshal(m)
		after = b
	}
	tx.X(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary,after) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, a, kind, action, c.Project, c.ID, r, summary, after)
}

// histMove writes the one history row of a hand move: where the card was (its column, and the stage whose gates it had to have passed), where it went, who asked and
// with which role. The checker reads it back (design 4.9: history records every move; only permitted moves succeed).
func (e *eng) histMove(tx Tx, cmd contract.Command, c *card, wfv int64, placement int, fromCol, gateFrom, to, summary string) {
	before, _ := json.Marshal(map[string]any{"stage": fromCol, "gate_from": gateFrom, "state": c.State, "placement": placement, "wfv": wfv})
	after, _ := json.Marshal(map[string]any{"stage": to, "cmd": cmd.ID, "role": cmd.Role})
	tx.X(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,before,after) VALUES ($1,'card','card.moved',$2,$3,$4,$5,
		$6::jsonb || coalesce((SELECT jsonb_build_object('node',engine_node,'wfv',workflow_version_id::text) FROM ao.cards WHERE id=$3 AND engine_node IS NOT NULL),'{}'))`, int64(cmd.By), c.Project, c.ID, summary, before, after)
}

// backKind names the send-back a row is about to record along ed. A round over the limit is not followed: the card blocks and asks, so it is not one yet.
func (c *card) backKind(kind, k string) string {
	if c.RoundsMax > 0 && c.Rounds[k] >= c.RoundsMax {
		return "held"
	}
	return kind
}

// sanitize makes a container name out of a run key.
func containerName(runKey string) string {
	var b strings.Builder
	for _, r := range runKey {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return "ao-" + b.String()
}

// cardGraph is the workflow the card runs: its pinned version without the steps its choice leaves out.
func (e *eng) cardGraph(ctx context.Context, tx Tx, c *card) *graph.Graph {
	return e.reducedFor(ctx, tx, c.WFV, c.Choice)
}

func (e *eng) reducedFor(ctx context.Context, tx Tx, version int64, choice []byte) *graph.Graph {
	g, err := e.reduced.For(version, e.graphFor(ctx, tx, version), choice)
	if err != nil {
		panic(err)
	}
	return g
}

func (e *eng) graphFor(ctx context.Context, tx Tx, id int64) *graph.Graph {
	e.gmu.Lock()
	g := e.graphs[id]
	e.gmu.Unlock()
	if g != nil {
		return g
	}
	var b []byte
	tx.Q1(`SELECT graph FROM ao.workflow_versions WHERE id=$1`, []any{id}, &b)
	g, err := graph.Parse(b)
	if err != nil {
		panic(err)
	}
	e.gmu.Lock()
	e.graphs[id] = g // versions are immutable: cached by id for good
	e.gmu.Unlock()
	return g
}
