package graph

// OwnerGateAfter is the owner gate that this verdict of a run at node id brings the card to with no other agent step before it. It follows the edges the engine follows: a verdict
// condition by the verdict, and the verdict itself at an agent's gate (approve goes on, escalate asks the owner).
func (g *Graph) OwnerGateAfter(id, verdict string) (string, bool) {
	n := g.Node(id)
	if n == nil || verdict == CouldNotFinish {
		return "", false
	}
	kind := Next
	if n.Type == Gate {
		switch verdict {
		case "escalate":
			return id, true
		case "approve", "pass":
		default:
			return "", false
		}
	}
	from := id
	if s := g.ChecksStepOf(id); s != nil { // a check: it asks the owner at its step, and its approval goes on from there
		switch verdict {
		case "escalate":
			return s.ID, true
		case "approve", "pass":
			from = s.ID
		default:
			return "", false
		}
	}
	seen := map[string]bool{}
	for at := from; ; {
		e, ok := g.EdgeOf(at, kind)
		if !ok || seen[e.To] {
			return "", false
		}
		at, seen[e.To], kind = e.To, true, Next
		m := g.Node(at)
		if m == nil {
			return "", false
		}
		switch m.Type {
		case Stage:
		case Condition:
			kind = verdict
		case Gate:
			switch {
			case m.Cfg.Gate == "owner":
				return at, true
			case m.Cfg.Gate == "none":
			case m.Cfg.Consumes == id && verdict == "escalate": // the gate reads this run's verdict itself
				return at, true
			case m.Cfg.Consumes == id && (verdict == "approve" || verdict == "pass"):
			default:
				return "", false
			}
		default:
			return "", false
		}
	}
}
