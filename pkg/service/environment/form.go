package environment

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// Form is everything the Environment form shows: the current version, and for each section the choices it is picked from (each from the service that owns them) and what a
// run is given by a rule of its own, read only.
type Form struct {
	Env        environment.Current
	Home       string // the form's own address (Home)
	UsedBy     string
	Workflow   bool     // the environment is a project's: its workflow asks for slots, and its agents are shown
	Never      []string // the never list
	NeverWords string   // why the never list cannot be read ("" when it can)
	Slots      []SlotRow
	Extra      []ServerTick // "every run of this project also gets"
	Always     []string     // the servers every run gets (memory)
	Owned      []string     // the agents' own servers
	Skills     []SkillTick
	SkillWords []string // why the skills of a source, or of every source, cannot be listed
	Files      []FileTick
	ToolCreds  []ToolCred
	Agents     []AgentView
	Versions   []environment.VersionRow
	Summary    []Line // what is set and what is missing, said first (summary.go)
}

// TargetsAnswer is the answer of the slot target when the project has targets: they answer it, the form does not.
const TargetsAnswer = "the project's targets"

// SlotRow is one slot the workflow asks for (or one answered that no node asks for any more: LeftOver), with its answer and the servers it can be answered with.
type SlotRow struct {
	Slot     string
	AskedBy  []string // the nodes that ask, in words
	Answer   string   // the server's name, NoneChoice, or "" for no answer yet
	LeftOver bool
	Choices  []ServerTick
	Warn     string // the answer is a server started inside the run that this image does not carry
	Targets  bool   // the slot target: answered by the project's targets, not here (shown read-only, with a link to the Targets tab)
}

// ServerTick is one tool server a project may pick.
type ServerTick struct {
	ID             int64
	Name, Where    string
	Label          string // the server in a slot's list: its name, kind and scope
	Stdio, Carried bool   // started inside the run; the image carries it
	Selected       bool
	Note           string // held, but not offered now: why
}

// SkillTick is one skill of a registered skill source.
type SkillTick struct {
	Name                               string // the qualified name a list holds (<source>/<skill>, a bare name for local)
	Source, Skill, Description, Commit string
	Selected                           bool
	Note                               string // held, but not in its source now
}

// FileTick is one secret-file credential the environment's project may give a run as a file.
type FileTick struct {
	ID                 int64
	Name, Ref, Project string // Project "" = shared
	File               string
	InRO, Selected     bool
	Refusal            string // held, but the picker's rule refuses it now
}

// ToolCred is a tool credential a server of this environment signs in with: the broker adds it, the agent never sees it.
type ToolCred struct{ Server, Credential string }

// AgentView is an agent the workflow runs, read only: its harness, provider and model are chosen on the agent (D-1).
type AgentView struct {
	environment.AgentRole
	Nodes  []string // the nodes it runs
	Key    string   // the provider's key credential ("" for none)
	KeyVar string   // the environment variable the harness reads the key from
	Held   bool     // the broker keeps the key: the variable holds a placeholder
	Hosts  []string // what every run of the agent may reach for its model, besides the environment's hosts
}

// Form is the form of the environment ref names.
func (s *Service) Form(ctx context.Context, ref Ref) (Form, error) {
	c, err := s.Find(ctx, ref)
	if err != nil {
		return Form{}, err
	}
	f := Form{Env: c, Home: Home(c), UsedBy: UsedBy(c), Workflow: OwnsWorkflow(c)}
	if f.Never, err = s.never(ctx); err != nil {
		f.NeverWords = err.Error()
	}
	if f.Versions, err = s.UoW.Read().Environments().Versions(ctx, c.Name, 20); err != nil {
		return f, err
	}
	all, err := s.ToolServers.List(ctx)
	if err != nil {
		return f, err
	}
	p, err := s.ToolServers.Picker(ctx, c.Project)
	if err != nil {
		return f, err
	}
	var nodes []environment.WorkflowNode
	var roles []environment.AgentRole
	if f.Workflow {
		if nodes, roles, err = s.UoW.Read().Environments().Workflow(ctx, c.Project); err != nil {
			return f, err
		}
	}
	f.Slots = slotRows(c, nodes, all, p)
	if f.Workflow && c.Project != "" {
		targets, err := s.UoW.Read().Targets().List(ctx, c.Project)
		if err != nil {
			return f, err
		}
		for i := range f.Slots {
			if f.Slots[i].Targets && len(targets) > 0 { // the project's targets answer the slot target
				f.Slots[i].Answer = TargetsAnswer
			}
		}
	}
	f.Extra = extraTicks(c, all, p)
	for _, x := range p.Always {
		f.Always = append(f.Always, x.Name)
	}
	for _, x := range p.Owned {
		f.Owned = append(f.Owned, x.Name+" (the "+x.OwnerAgent+"'s own)")
	}
	f.Skills, f.SkillWords = s.skillTicks(ctx, c.Skills)
	if f.Files, err = s.fileTicks(ctx, c); err != nil {
		return f, err
	}
	var targets []integrations.Target
	if f.Workflow {
		if targets, err = s.UoW.Read().Targets().List(ctx, c.Project); err != nil {
			return f, err
		}
	}
	f.ToolCreds = toolCreds(c, targets, all)
	f.Agents = s.agentViews(ctx, nodes, roles)
	f.Summary = s.summary(ctx, f)
	return f, nil
}

func byID(all []integrations.ToolServer) map[int64]integrations.ToolServer {
	out := make(map[int64]integrations.ToolServer, len(all))
	for _, x := range all {
		out[x.ID] = x
	}
	return out
}

func tick(c environment.Current, x integrations.ToolServer, note string) ServerTick {
	t := ServerTick{ID: x.ID, Name: x.Name, Where: x.Transport + " · " + x.Address() + " · " + strings.ToLower(x.ScopeWords()), Stdio: x.Transport == integrations.TransportStdio, Note: note}
	t.Carried = slices.Contains(c.Image.Carried, x.Name)
	t.Label = x.Name + " · " + strings.ToLower(x.KindWords()) + " · " + strings.ToLower(x.ScopeWords())
	return t
}

// heldNote says why a server the environment holds is not offered now.
func heldNote(x integrations.ToolServer) string {
	switch {
	case x.OwnerAgent != "":
		return "Held, but it does nothing here: it is the " + x.OwnerAgent + "'s own, given to that agent only."
	case x.Fixed():
		return "Held, but every run gets it anyway."
	}
	return "Held, but not offered now: it is project " + x.Scope.Project + "'s own."
}

// slotRows is one row per slot the workflow's nodes ask for, then one per answered slot no node asks for any more; each offers the servers the project may use (the
// picker) and keeps a held server that the picker no longer offers, with why.
// modeWord says a step's mode as the owner reads it.
func modeWord(m string) string {
	switch m {
	case "ro":
		return "read-only"
	case "rw":
		return "read-write"
	}
	return m
}

func slotRows(c environment.Current, nodes []environment.WorkflowNode, all []integrations.ToolServer, p integrations.ToolPicker) []SlotRow {
	asked, ids := environment.AskedSlots(nodes), byID(all)
	label := map[string]string{}
	for _, n := range nodes {
		name := n.Name
		if name == "" {
			name = "a step"
		}
		label[n.ID] = name + " (" + n.Agent + ", " + modeWord(n.Mode) + ")" // the step's name, never its id
	}
	var names []string
	for s := range asked {
		names = append(names, s)
	}
	for s := range c.Slots {
		if _, ok := asked[s]; !ok {
			names = append(names, s)
		}
	}
	sort.Strings(names)
	var out []SlotRow
	for _, sl := range names {
		row := SlotRow{Slot: sl, LeftOver: asked[sl] == nil, Targets: sl == environment.TargetSlot}
		for _, id := range asked[sl] {
			row.AskedBy = append(row.AskedBy, label[id])
		}
		a, answered := c.Slots[sl]
		for _, x := range p.Offered {
			t := tick(c, x, "")
			t.Selected = answered && a.Server == x.ID
			row.Choices = append(row.Choices, t)
		}
		switch x, known := ids[a.Server]; {
		case !answered:
		case a.None:
			row.Answer = NoneChoice
		case !known:
			row.Answer = "a server that is gone (id " + strconv.FormatInt(a.Server, 10) + ")"
		default:
			row.Answer = x.Name
			if !p.Offers(x.ID) {
				t := tick(c, x, heldNote(x))
				t.Selected = true
				row.Choices = append(row.Choices, t)
			}
			if x.Transport == integrations.TransportStdio && !slices.Contains(c.Image.Carried, x.Name) {
				row.Warn = "This image does not carry " + x.Name + ", so no run is given it. Build an image that does on the Container tab's Image page, or answer None."
			}
		}
		out = append(out, row)
	}
	return out
}

// extraTicks is "every run of this project also gets": the servers the picker offers, ticked as the environment lists them, and any listed one it no longer offers.
func extraTicks(c environment.Current, all []integrations.ToolServer, p integrations.ToolPicker) []ServerTick {
	var out []ServerTick
	for _, x := range p.Offered {
		t := tick(c, x, "")
		t.Selected = slices.Contains(c.Extra, x.ID)
		out = append(out, t)
	}
	ids := byID(all)
	for _, id := range c.Extra {
		if x, ok := ids[id]; ok && !p.Offers(id) {
			t := tick(c, x, heldNote(x))
			t.Selected = true
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// toolCreds is each credential a server this environment gives a run signs in with (its slots' answers, its ticks and its targets' servers).
func toolCreds(c environment.Current, targets []integrations.Target, all []integrations.ToolServer) []ToolCred {
	used := slices.Clone(c.Extra)
	for _, t := range targets {
		used = append(used, t.Server.ID)
	}
	for _, a := range c.Slots {
		if a.Server > 0 {
			used = append(used, a.Server)
		}
	}
	var out []ToolCred
	seen := map[string]bool{}
	for _, x := range all {
		if !slices.Contains(used, x.ID) {
			continue
		}
		for _, cred := range []string{x.Auth.Cred, x.Auth.User} {
			if cred != "" && !seen[x.Name+"\x00"+cred] {
				seen[x.Name+"\x00"+cred] = true
				out = append(out, ToolCred{Server: x.Name, Credential: cred})
			}
		}
	}
	return out
}
