package rules

// Node is a node as the model reads it.
type Node struct {
	ID, Type                 string
	Key, Kind, Name          string // stage
	Gate, Approver, Consumes string // gate
	Agent                    string // agent node: the agent that runs there
	Mode                     string // agent node: ro or rw
	WIP                      bool
	Retries                  int
	On                       string // condition
	Values                   []string
	Action                   string // connector
}

// Edge is an edge as the model reads it.
type Edge struct {
	From, To, Kind string
	Loop           bool
	Decision       string // the question an edge to Blocked asks ("restore": the Live check failed)
}

// N returns a node by id.
func (g *Graph) N(id string) (Node, bool) {
	for _, n := range g.Nodes {
		if n.ID == id {
			return Node{ID: n.ID, Type: n.Type, Key: n.Cfg.Key, Kind: n.Cfg.Kind, Name: n.Cfg.Name, Gate: n.Cfg.Gate, Approver: n.Cfg.Approver, Agent: n.Cfg.Agent, Mode: n.Cfg.Mode, Consumes: n.Cfg.Consumes, WIP: n.Cfg.WIP, Retries: n.Cfg.Retries, Action: n.Cfg.Action}, true
		}
	}
	return Node{}, false
}

// EdgeOf returns the edge of this kind leaving a node.
func (g *Graph) EdgeOf(from, kind string) (Edge, bool) {
	for _, e := range g.Edges {
		if e.From == from && e.Kind == kind {
			return Edge{e.From, e.To, e.Kind, e.Loop, e.Decision}, true
		}
	}
	return Edge{}, false
}

// StageNode returns the stage node of a stage key.
func (g *Graph) StageNode(key string) (Node, bool) {
	for _, n := range g.Nodes {
		if n.Type == "stage" && n.Cfg.Key == key {
			x, _ := g.N(n.ID)
			return x, true
		}
	}
	return Node{}, false
}

// Counted tells whether following the edge counts a round.
func (e Edge) Counted() bool { return e.Kind == "back" || e.Loop }

// Idx is the position of a column in the board order.
func (g *Graph) Idx(col string) int { return g.idx(col) }
