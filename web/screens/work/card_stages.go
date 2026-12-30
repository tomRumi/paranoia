package work

import (
	"agent_orchestrator/pkg/blockfix"
	"html/template"

	"agent_orchestrator/pkg/graph"
)

// stageViews fills the card's stage select, its stepper and its Start button from the workflow graph g: where the card is (state, stage; a Blocked card is shown in Blocked and its stepper
// at the stage it was blocked in, blockedFrom), and whether its viewer may move it (canMove: a card in the Backlog then has Start).
func (cp *cardPage) stageViews(g *graph.Graph, state, stage string, blockedFrom *string, canMove bool) {
	curKey := stage
	if state == "idle" {
		curKey = g.Implicit["backlog"].Key
	}
	stages := g.Stages()
	curIdx := 0
	for i, s := range stages {
		if s.Key == curKey {
			curIdx = i
		}
	}
	if cp.Blocked && blockedFrom != nil {
		for i, s := range stages {
			if s.Key == *blockedFrom {
				curIdx = i
			}
		}
	}
	shown := []graph.StageInfo{}
	for _, s := range stages {
		sel := s.Key == curKey
		if cp.Blocked {
			sel = s.Kind == "blocked"
		}
		cp.StageOptions = append(cp.StageOptions, opt{s.Key, s.Name, sel})
		if sel {
			cp.StageIcon = s.Icon
			switch s.Kind {
			case "backlog":
				cp.StageIcon = "backlog"
			case "blocked":
				cp.StageIcon = "blocked"
			}
		}
		if s.Kind != "blocked" {
			shown = append(shown, s)
		}
	}
	cp.stepper(g, stages, shown, state, curIdx)
	if cp.StartTo, cp.StartName = firstWorking(g); state == "idle" && canMove {
		cp.CanStart = cp.StartTo != ""
	}
}

// stepper is the card's stepper: one step for each stage but Blocked (shown), done up to the current stage (curIdx among stages), with the gate of each stage said.
func (cp *cardPage) stepper(g *graph.Graph, stages, shown []graph.StageInfo, state string, curIdx int) {
	idxOf := func(k string) int {
		for i, s := range stages {
			if s.Key == k {
				return i
			}
		}
		return -1
	}
	for i, s := range shown {
		sv := stepVM{Name: s.Name, Last: i == len(shown)-1, ShieldPath: template.HTML(iconPath("shield")), ChevPath: template.HTML(iconPath("chevr"))}
		si := idxOf(s.Key)
		switch {
		case state == "done":
			sv.Icon = "ok"
			if s.Kind == "done" {
				sv.Icon, sv.Cur = "done", true
			}
		case si < curIdx:
			sv.Icon = "ok"
		case si == curIdx:
			sv.Icon, sv.Cur = s.Icon, true
			if s.Kind == "backlog" {
				sv.Icon = "backlog"
			}
		default:
			sv.Icon = "queued"
		}
		for _, n := range g.Nodes {
			if n.Holds() && g.StageOf(n.ID) == s.Key {
				if n.Type == graph.Checks {
					sv.Gate = "every check passes"
				} else if n.Cfg.Gate == "owner" {
					sv.Gate = "owner approves"
				} else {
					sv.Gate = n.Cfg.Approver + " passes"
				}
			}
		}
		cp.Stepper = append(cp.Stepper, sv)
	}
}

// firstWorking is the first working stage of the workflow g: where Start, on the card page and on the board's tile, takes a card of the Backlog.
func firstWorking(g *graph.Graph) (key, name string) {
	var opts []opt
	kindOf := map[string]string{}
	for _, s := range g.Stages() {
		opts = append(opts, opt{s.Key, s.Name, false})
		kindOf[s.Key] = s.Kind
	}
	return startOf(opts, kindOf)
}

// startOf is the first working stage of the card's workflow, the one Start moves a Backlog card to: the first option that is not the Backlog, Done or Blocked. kindOf says each stage's kind.
// None ("" key): the workflow has no working stage.
func startOf(opts []opt, kindOf map[string]string) (key, name string) {
	for _, o := range opts {
		switch kindOf[o.Key] {
		case "backlog", "done", "blocked":
			continue
		}
		return o.Key, o.Name
	}
	return "", ""
}

// defaultFix is the page that fixes a Blocked card when its block named none: blockfix.For, the one function the board tile and the run page use too.
func defaultFix(tag, slug, reason string) (href, label string) {
	return blockfix.For(tag, slug, reason)
}
