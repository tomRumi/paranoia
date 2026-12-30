package invariants

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
)

// The invariants read the pinned graph out of the database and understand it with the small structures below. They deliberately do not import pkg/graph or
// pkg/engine: a checker that shares code with the thing it checks shares its mistakes.

type gnode struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Cfg  struct {
		Key      string `json:"key"`
		Kind     string `json:"kind"`
		Name     string `json:"name"`
		Gate     string `json:"gate"`
		Approver string `json:"approver"`
		Consumes string `json:"consumes"`
		WIP      bool   `json:"wip"`
		Action   string `json:"action"`
		Retries  int    `json:"retries"`
		Runs     string `json:"runs"`
		Needed   string `json:"needed_when"`
		With     bool   `json:"goes_with_step"`
		Evidence []struct {
			Kind     string          `json:"kind"`
			Required bool            `json:"required"`
			Check    json.RawMessage `json:"check"`
		} `json:"evidence"`
	} `json:"cfg"`
}

type gedge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"`
	Loop bool   `json:"loop"`
}

// checkOf says whether node is one of the checks of the Checks step: tied to it by a policy edge.
func (g *G) checkOf(step, node string) bool {
	return g.nodes[step].Type == "checks" && slices.ContainsFunc(g.edges, func(e gedge) bool { return e.From == step && e.To == node && e.Kind == "policy" })
}

// G is a workflow version as the checker sees it.
type G struct {
	nodes   map[string]gnode
	edges   []gedge
	moves   map[string][][2]string
	Backlog string
	Blocked string
	stageOf map[string]string
	order   []string // the work stages in board order, Done last (not Backlog, not Blocked)
	idx     map[string]int
}

func parseG(raw []byte) (*G, error) {
	var j struct {
		Implicit map[string]struct {
			Key string `json:"key"`
		} `json:"implicit"`
		Nodes []gnode                `json:"nodes"`
		Edges []gedge                `json:"edges"`
		Moves map[string][][2]string `json:"moves"`
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, err
	}
	g := &G{nodes: map[string]gnode{}, edges: j.Edges, moves: j.Moves, Backlog: j.Implicit["backlog"].Key, Blocked: j.Implicit["blocked"].Key, stageOf: map[string]string{}, idx: map[string]int{}}
	trigger := ""
	for _, n := range j.Nodes {
		g.nodes[n.ID] = n
		if n.Type == "trigger" {
			trigger = n.ID
		}
	}
	// walk the main path: every edge except back, loop and policy edges
	seen := map[string]bool{}
	var walk func(id, cur string)
	walk = func(id, cur string) {
		n, ok := g.nodes[id]
		if !ok || seen[id] {
			return
		}
		seen[id] = true
		if n.Type == "stage" {
			cur = n.Cfg.Key
			g.order = append(g.order, cur)
		}
		g.stageOf[id] = cur
		for _, e := range g.edges {
			if e.From == id && e.Kind != "policy" && e.Kind != "back" && !e.Loop {
				walk(e.To, cur)
			}
		}
	}
	walk(trigger, "")
	var work, done []string
	for _, k := range g.order {
		if g.isDoneStage(k) {
			done = append(done, k)
		} else {
			work = append(work, k)
		}
	}
	g.order = append(work, done...)
	g.idx[g.Backlog] = 0
	for i, k := range g.order {
		g.idx[k] = i + 1
	}
	g.idx[g.Blocked] = len(g.order) + 1
	return g, nil
}

// lastWorkStage is the stage whose nodes lead into the end stage: the stage a card works in just before Done.
func (g *G) lastWorkStage() string {
	for _, e := range g.edges {
		if e.Kind == "policy" || e.Kind == "back" || e.Loop {
			continue
		}
		if to, ok := g.nodes[e.To]; ok && to.Type == "stage" && to.Cfg.Kind == "done" {
			return g.stageOf[e.From]
		}
	}
	return ""
}

func (g *G) isDoneStage(key string) bool {
	for _, n := range g.nodes {
		if n.Type == "stage" && n.Cfg.Key == key && n.Cfg.Kind == "done" {
			return true
		}
	}
	return false
}

// stageNode returns the stage node of a stage key.
func (g *G) stageNode(key string) (gnode, bool) {
	for _, n := range g.nodes {
		if n.Type == "stage" && n.Cfg.Key == key {
			return n, true
		}
	}
	return gnode{}, false
}

func (g *G) wipStage(key string) bool {
	n, ok := g.stageNode(key)
	return ok && n.Cfg.WIP
}

// before: the nodes from which `to` can be reached along the main path, `to` itself excluded.
func (g *G) before(to string) map[string]bool {
	out := map[string]bool{}
	for id := range g.nodes {
		if id == to {
			continue
		}
		seen := map[string]bool{}
		var reach func(string) bool
		reach = func(x string) bool {
			if x == to {
				return true
			}
			if seen[x] {
				return false
			}
			seen[x] = true
			for _, e := range g.edges {
				if e.From == x && e.Kind != "policy" && e.Kind != "back" && !e.Loop && reach(e.To) {
					return true
				}
			}
			return false
		}
		if reach(id) {
			out[id] = true
		}
	}
	return out
}

func (g *G) gates() []gnode {
	var o []gnode
	for _, n := range g.nodes {
		if n.Type == "gate" && n.Cfg.Gate != "none" || n.Type == "checks" {
			o = append(o, n)
		}
	}
	return o
}

// Graphs caches graphs by version id (versions are immutable).
type Graphs struct {
	mu sync.Mutex
	m  map[int64]*G
}

func (c *Graphs) get(ctx context.Context, tx pgx.Tx, id int64) (*G, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[int64]*G{}
	}
	if g := c.m[id]; g != nil {
		return g, nil
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT graph FROM ao.workflow_versions WHERE id=$1`, id).Scan(&raw); err != nil {
		return nil, fmt.Errorf("workflow version %d: %w", id, err)
	}
	g, err := parseG(raw)
	if err != nil {
		return nil, err
	}
	c.m[id] = g
	return g, nil
}

// gatesFor is the gates this card has to pass: all but those that go with a step the card runs without (PAR-56).
func (g *G) gatesFor(ctx context.Context, tx pgx.Tx, card int64) ([]gnode, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT step_choice FROM ao.cards WHERE id=$1`, card).Scan(&raw); err != nil {
		return nil, err
	}
	var ch struct {
		Off  []string          `json:"off"`
		When map[string]string `json:"when"`
	}
	if raw != nil {
		if err := json.Unmarshal(raw, &ch); err != nil {
			return nil, err
		}
	}
	over := map[string]bool{}
	for _, id := range ch.Off {
		if n := g.nodes[id]; n.Cfg.Runs == "per_card" && n.Cfg.Needed == ch.When[id] {
			for _, e := range g.edges {
				if e.From == id && e.Kind == "next" && g.nodes[e.To].Cfg.With {
					over[e.To] = true
				}
			}
		}
	}
	var out []gnode
	for _, gt := range g.gates() {
		if !over[gt.ID] {
			out = append(out, gt)
		}
	}
	return out, nil
}
