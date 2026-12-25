package environment

import (
	"fmt"
	"slices"
)

// Compose is what a run of in gets. Pure, total and deterministic: the same inputs give the same plan, and nothing is left out silently (what cannot be given is a Problem).
func Compose(in Inputs) RunPlan {
	p := RunPlan{Node: in.Node, Mode: in.Mode, EnvVersion: in.Env.Number, Image: in.Env.Image, Harness: in.Harness, AllowDangerous: in.Env.AllowDangerous, Skills: skillUses(in), Sources: slices.Clone(in.AllSkills)}
	fileMode := in.Mode
	if in.Session { // no card and no reviewer between the owner's words and the agent: a login only rw runs may have stays out
		fileMode = "ro"
	}
	p.Files, p.Problems = files(in.Env, fileMode)
	if !in.NoToolServers { // an agent set to no tool servers (the researcher) gets no server of any list, no memory and no credential file: its run can only read and answer
		p.Tools = tools(in)
	} else {
		p.Files = nil
	}
	p.Targets = targetUses(in, p.Tools)
	for i := range p.Files {
		p.Files[i].Credential = in.Names[p.Files[i].Secret]
	}
	p.Problems = append(append(p.Problems, unanswered(in)...), stdioNotCarried(in)...)
	p.Egress = EgressList(in.Env.Egress, in.Mode, in.Provider)
	if !in.Session { // a session reaches its targets through the broker only, never from its own container
		p.Egress = append(p.Egress, targetEgress(in, p.Tools, p.Egress)...)
	}
	return p
}

// skillUses are the run's skills: its agent's role skills, then the environment's, each name once (the first reason kept).
func skillUses(in Inputs) []SkillUse {
	var out []SkillUse
	seen := map[string]bool{}
	for _, l := range []struct {
		names []string
		why   string
	}{{in.Role, WhyRole}, {in.Env.Skills, WhyProject}} {
		for _, n := range l.names {
			if n != "" && !seen[n] {
				seen[n] = true
				out = append(out, SkillUse{Name: n, Why: l.why})
			}
		}
	}
	return out
}

// unanswered are the slots the run's node asks for that the environment has no answer for (not a server, not None): the run starts without them, which the page says first.
func unanswered(in Inputs) []Finding {
	var out []Finding
	for _, n := range in.Workflow {
		if n.ID != in.Node {
			continue
		}
		for _, slot := range n.Slots {
			if slot == TargetSlot && len(in.Targets) > 0 { // the project's targets answer it
				continue
			}
			if slot == TargetSlot {
				if a, ok := in.Env.Slots[slot]; !ok || a.Server > 0 {
					out = append(out, Finding{Code: ProblemSlot, Name: slot, Text: "this step works on the project's targets, and the project has none, so the run starts without one. Add one on the project's Targets tab"})
				}
				continue
			}
			if _, ok := in.Env.Slots[slot]; !ok && slot != "" && !Fixed(slot) {
				out = append(out, Finding{Code: ProblemSlot, Name: slot, Text: fmt.Sprintf("this step calls the tool server %s, and the environment has not chosen one for it, so the run starts without it. Choose one under Tool servers", slot)})
			}
		}
	}
	return out
}

// tools are the run's tool servers in grant order (design 4.2, 6.4): the servers its environment lists, then those of the slots its node lists that its project has filled, then every
// http server marked all_runs (memory: the same for every env, project and agent; a brainstorm run gets none of these), each once. A server an agent owns is granted by the agent, not
// by where it runs: to that agent's runs with no card (last, by id), and to no other run even when an environment or a slot lists it.
func tools(in Inputs) []ToolUse {
	ids := sortedIDs(in.Servers)
	seen := map[int64]bool{}
	for _, id := range ids {
		seen[id] = in.Servers[id].Owner != 0 // never through the environment, a slot or all_runs
	}
	var out []ToolUse
	add := func(id int64, why string) {
		if seen[id] {
			return
		}
		seen[id] = true
		if s, ok := in.Servers[id]; ok { // a list naming a server that is gone gives nothing
			out = append(out, use(s, in.Env.Carried, why))
		}
	}
	for _, id := range in.Env.Extra {
		add(id, WhyEnv)
	}
	if in.Session {
		for _, t := range slotTargets(in) {
			add(t.Server, WhySessionTarget(t.Name))
		}
	}
	for _, n := range in.Workflow {
		if n.ID != in.Node {
			continue
		}
		for _, slot := range n.Slots {
			if slot == TargetSlot { // the project's targets, not the environment's answer, are the source of this slot
				for _, t := range slotTargets(in) {
					add(t.Server, WhyTarget(t.Name, n.ID))
				}
			} else if a := in.Env.Slots[slot]; a.Server > 0 {
				add(a.Server, WhySlot(slot, n.ID))
			}
		}
	}
	if in.Mode != "brainstorm" {
		for _, id := range ids {
			if s := in.Servers[id]; s.AllRuns && s.Kind == KindHTTP {
				add(id, WhyEveryRun)
			}
		}
	}
	for _, id := range ids {
		if s := in.Servers[id]; s.Owner != 0 && s.Owner == in.Agent && in.CardLess {
			out = append(out, use(s, in.Env.Carried, WhyOwn))
		}
	}
	for i, u := range out { // the project's own servers: not memory (every run has it) and not the agent's own
		if s := in.Servers[u.ID]; in.Session && u.Kind == KindHTTP && !s.AllRuns && s.Owner == 0 {
			out[i].Access = true
		}
	}
	return out
}

func use(s Server, carried []string, why string) ToolUse {
	return ToolUse{ID: s.ID, Name: s.Name, Kind: s.Kind, Carried: s.Kind == KindStdio && slices.Contains(carried, s.Name), Why: why}
}

func sortedIDs(m map[int64]Server) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// files are the environment's tool credentials a run of mode gets. Every entry is checked first, whatever the mode (one bad entry makes the environment wrong for every run, not only
// for the runs that would get it); then only an rw run gets one not marked in_ro (design 7: "In ro only when in_ro"; brainstorm is not rw).
func files(env Environment, mode string) ([]FileUse, []Finding) {
	if env.FilesUnreadable != "" {
		return nil, []Finding{{Code: ProblemFiles, Text: "the environment's secrets list cannot be read: " + env.FilesUnreadable}}
	}
	seen := map[string]bool{}
	for _, u := range env.Files {
		if !SecretFileName(u.File) || seen[u.File] {
			return nil, []Finding{{Code: ProblemFiles, Name: u.File, Text: fmt.Sprintf("the environment gives a secret as the file %q, which is not one plain file name of its own (a letter or digit first, then letters, digits, . _ -)", u.File)}}
		}
		seen[u.File] = true
	}
	var out []FileUse
	for _, u := range env.Files {
		if mode == "rw" || u.InRO {
			out = append(out, u)
		}
	}
	return out, nil
}

// stdioNotCarried are the stdio servers the run's own node asks for (a filled slot of that node) that the image does not carry, each once: the plan of a step says only what that step
// is missing. The project-wide check, which finds a missing piece before any run starts, is WorkflowStdioMissing.
func stdioNotCarried(in Inputs) []Finding {
	return notCarried(in, func(n NodeSlots) bool { return n.ID == in.Node })
}

// WorkflowStdioMissing are the stdio servers that a filled slot of ANY step of the project's workflow names and the environment's image does not carry, each once: the readiness check
// finds a missing piece before the first run of any role. It is a fact of the project, not of one step, so it is not in any step's plan. A project made in the GUI starts on the bare
// template image, which carries none, so its browser slot is filled and no run gets the browser.
func WorkflowStdioMissing(in Inputs) []Finding {
	return notCarried(in, func(NodeSlots) bool { return true })
}

func notCarried(in Inputs, wanted func(NodeSlots) bool) []Finding {
	var out []Finding
	seen := map[string]bool{}
	for _, n := range in.Workflow {
		if !wanted(n) {
			continue
		}
		for _, slot := range n.Slots {
			s, ok := in.Servers[in.Env.Slots[slot].Server]
			if !ok || s.Kind != KindStdio || seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			if !slices.Contains(in.Env.Carried, s.Name) {
				out = append(out, Finding{Code: ProblemStdio, Name: s.Name, Text: fmt.Sprintf("the workflow fills a slot with %s, which the environment's image does not carry: no run is given it", s.Name)})
			}
		}
	}
	return out
}
