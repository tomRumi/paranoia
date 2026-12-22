package graph

import "encoding/json"

// The rules of binding that hold each target of a project (migration 0740) to its access. Restore points and publish stay the project's connector.

// BindTarget is one target of the project as binding needs it.
type BindTarget struct {
	Name      string `json:"name"`
	MayChange bool   `json:"may_change"` // agents may change it: an rw step is rw there
}

// ParseBindTargets reads store.ProjectTargetsSQL, a JSON list of {name, may_change}; what cannot be read lists no target, as the slots do.
func ParseBindTargets(raw []byte) []BindTarget {
	var out []BindTarget
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

// bindTargets holds an rw step that names the slot target: without restore_point it is refused where the project has a connector (the way back is the connector's), and with targets
// the finding names each target the step is rw on, one the agents may change; a project whose targets the agents may only read has none, for the step is never rw there.
func (p Project) bindTargets(node string, restorePoint bool, bad func(Finding, string, ...any)) {
	if restorePoint || !p.HasConnector {
		return
	}
	if len(p.Targets) == 0 {
		bad(Finding{Node: node}, "%s: an rw step on the target without restore_point is refused because the project has a connector", node)
		return
	}
	for _, t := range p.Targets {
		if t.MayChange {
			bad(Finding{Node: node}, "%s: an rw step on the target %s without restore_point is refused because the project has a connector", node, t.Name)
		}
	}
}
