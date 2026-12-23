package actions

import (
	"context"
	"encoding/json"
	"strings"

	"agent_orchestrator/pkg/contract"
	dwf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
)

// A workflow save that gives the deputy-owner more than it has (graph.Widens: a new move target of its own, an owner gate taken from the owner) waits for the owner's Do it, whatever
// the switches say (pkg/deputy/tools holds).

const deputyRole = "deputy-owner"

// Widening is what the named action on this input would let the deputy-owner do that it cannot now, in words; "" for none, and for a call that Do refuses anyway.
func (g *Gateway) Widening(ctx context.Context, name string, in json.RawMessage) (string, error) {
	a, ok := g.find(name)
	if !ok || a.Widens == nil {
		return "", nil
	}
	if on, err := g.on(ctx, a.Class); err != nil || !on || g.judge(ctx, a, in) != nil {
		return "", nil
	}
	return a.Widens(ctx, in)
}

// proposedSave is a save as the comparison reads it: the workflow, the version id it is made over and the graph it would write (nil: the save itself refuses).
type proposedSave struct {
	slug string
	base int64
	next func(cur dwf.Workflow) (*graph.Graph, error)
}

// widenedSaves adds Widens to the workflow saves that write a graph; workflows_new makes a template nothing runs until one of these, or the owner, puts it on a project.
func widenedSaves(s Services, saves []Action) []Action {
	for i, a := range saves {
		switch a.Name {
		case "workflows_save":
			saves[i] = widening(a, s, readSave)
		case "workflows_save_moves":
			saves[i] = widening(a, s, readSaveMoves)
		case "workflows_restore":
			saves[i] = widening(a, s, s.readRestore)
		case "workflows_update_from_template":
			saves[i] = widening(a, s, s.readUpdate)
		}
	}
	return saves
}

func readSave(_ context.Context, in struct {
	Slug  string
	Base  int64
	Graph json.RawMessage
}) (proposedSave, error) {
	return proposedSave{in.Slug, in.Base, func(dwf.Workflow) (*graph.Graph, error) {
		g, err := graph.Parse(in.Graph)
		if err != nil {
			return nil, nil // the save refuses it in its own words
		}
		return g, nil
	}}, nil
}

func readSaveMoves(_ context.Context, in struct {
	Slug   string
	Base   int64
	Role   string
	Ticked []string
}) (proposedSave, error) {
	return proposedSave{in.Slug, in.Base, func(cur dwf.Workflow) (*graph.Graph, error) { return withMoves(cur.G, in.Role, in.Ticked) }}, nil
}

func (s Services) readRestore(ctx context.Context, in struct {
	Slug string
	Base int64
	N    int
}) (proposedSave, error) {
	return proposedSave{in.Slug, in.Base, func(dwf.Workflow) (*graph.Graph, error) { return s.Workflows.VersionGraph(ctx, in.Slug, in.N) }}, nil
}

func (s Services) readUpdate(ctx context.Context, in struct {
	Project, Pick string
	Base          int64
	TemplateBase  int64 `json:"template_base"`
}) (proposedSave, error) {
	slug, err := s.Workflows.ProjectWorkflow(ctx, in.Project)
	return proposedSave{slug, in.Base, func(dwf.Workflow) (*graph.Graph, error) {
		t, err := s.Workflows.Workflow(ctx, in.Pick)
		if err == nil && t.VersionID != in.TemplateBase {
			err = contract.Refuse(409, "not updated: the template %s is at base %d, not %d.", in.Pick, t.VersionID, in.TemplateBase)
		}
		return t.G, err
	}}, err
}

// widening adds Widens to a workflow save. read gets the input the action has already decoded strictly.
func widening[T any](a Action, s Services, read func(ctx context.Context, in T) (proposedSave, error)) Action {
	a.Widens = func(ctx context.Context, raw json.RawMessage) (string, error) {
		var in T
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		p, err := read(ctx, in)
		if err != nil {
			return "", err
		}
		cur, err := s.Workflows.Workflow(ctx, p.slug)
		if err != nil {
			return "", err
		}
		// The comparison holds only for the version the save is made over: were that another, a change in between could make the save a widening nobody compared.
		if p.base != cur.VersionID {
			return "", contract.Refuse(409, "not saved: workflow %s is at base %d, not %d. Read it again (workflows_get) and save over that.", p.slug, cur.VersionID, p.base)
		}
		next, err := p.next(cur)
		if err != nil || next == nil {
			return "", err
		}
		w := graph.Widens(cur.G, next, deputyRole)
		if len(w) == 0 {
			return "", nil
		}
		return "In workflow " + p.slug + " this would mean: " + strings.Join(w, "; ") + ".", nil
	}
	return a
}

// withMoves is the graph SaveMoves would write for the deputy-owner: its row replaced by the ticked "from>to" cells.
func withMoves(g *graph.Graph, role string, ticked []string) (*graph.Graph, error) {
	if g == nil || strings.TrimSpace(role) != deputyRole {
		return nil, nil
	}
	b, err := g.MarshalIndent()
	if err != nil {
		return nil, err
	}
	next, err := graph.Parse(b)
	if err != nil {
		return nil, err
	}
	row := [][2]string{}
	for _, t := range ticked {
		from, to, ok := strings.Cut(t, ">")
		_, a := next.StageByKey(from)
		_, z := next.StageByKey(to)
		if ok && a && z && from != to {
			row = append(row, [2]string{from, to})
		}
	}
	if next.Moves == nil {
		next.Moves = map[string][][2]string{}
	}
	next.Moves[deputyRole] = row
	return next, nil
}
