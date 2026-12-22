package ready

import (
	"context"

	"agent_orchestrator/pkg/contract"
)

// Container is the part of readiness that needs the run's own container: the harness's `ready` verb (the launcher runs it).
type Container interface {
	Ready(ctx context.Context, sp contract.WakeSpec) (Report, error)
}

// Readiness is the whole check of design 10.1 for one run: the host side first (Host.Check), and only when the host is fine the container side. A host that cannot start a
// container (disk full, the proxy down, the vault sealed) is told before a container is made. The engine asks this and nothing else.
type Readiness struct {
	Host      *Host     // nil: no host-side check
	Container Container // nil: no container-side check
}

// Ready runs the host side and then, if it found no problem, the container side, and returns one report with everything that was checked.
func (r Readiness) Ready(ctx context.Context, sp contract.WakeSpec) (Report, error) {
	rep := Report{Ready: true, Problems: []Problem{}}
	if r.Host != nil {
		h, err := r.Host.Check(ctx, sp.RunKey)
		if err != nil {
			return Report{}, err
		}
		rep.Checked = append(rep.Checked, h.Checked...)
		for _, p := range h.Problems {
			rep.Add(p)
		}
		if len(rep.Problems) > 0 {
			return rep, nil
		}
	}
	if r.Container != nil {
		c, err := r.Container.Ready(ctx, sp)
		if err != nil {
			return Report{}, err
		}
		rep.Checked = append(rep.Checked, c.Checked...)
		for _, p := range c.Problems {
			rep.Add(p)
		}
		if !c.Ready && len(c.Problems) == 0 {
			rep.Add(Problem{Code: "not_ready", Class: Configuration, Text: "The harness's ready check says not ready and names no problem. The harness does not follow the contract."})
		}
	}
	return rep, nil
}
