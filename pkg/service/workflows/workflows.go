// Package workflows is the service behind the workflow designer (design v3 M5): New workflow, Duplicate, Save, Validate, who may move what, Restore and Update from template. Every rule a
// save is held to lives here (the stale guard, the unchanged-graph refusal, the graph's own rules and the bound projects'), and so do its version row and its history row, so the page and
// any other caller (the deputy-owner) get the same checks and the same refusals. It imports the domain only: the store is behind domain/workflows.UnitOfWork.
package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	wf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
)

// Service reads and saves workflows and their versions. Ask is the connectors' side of a check (asked before any lock is taken).
type Service struct {
	UoW wf.UnitOfWork
	Ask wf.Asker
	// Saved runs after a workflow's new version is stored: an agent it names gets what it lacks (pkg/provision AfterSave). nil: nothing does.
	Saved func(context.Context)
}

// Meta is what the canvas needs besides the graph: the names it offers (agents, move roles, server slots) and the findings of the graph's own rules as it opens (a stored version may break
// a rule that came after it was saved: an evidence kind retired since).
type Meta struct {
	Agents, Roles, Servers []string
	Findings               []graph.Finding
}

// Checked is what a check says: the findings (placed, those on a node first), the projects checked and the canonical hash.
type Checked struct {
	Findings []graph.Finding
	Bound    []string
	SHA256   string
}

// edit is one new version: the graph, the version it was made from (Base: the version id the page was drawn on, 0 for a new workflow), what the connectors answered (asked before the lock),
// and who and why.
type edit struct {
	G            *graph.Graph
	Base         int64
	Template     int64 // the template version this version is copied from (Update from template); 0 for an edit
	Asked        map[string]wf.Offer
	Note, Action string
	By           int64
}

func needActor(by contract.ActorID) error {
	if by <= 0 {
		return contract.Refuse(400, "a change needs the actor who made it")
	}
	return nil
}

// catalog is what names in a graph are checked against: the agents and their move roles. Env and server slots are the workflow's own names, filled per project; the bound projects' check
// holds them, so the catalog leaves them open (pkg/graph Catalog: a nil set skips the check).
func catalog(ctx context.Context, r wf.Repos) (graph.Catalog, []string, error) {
	as, err := r.Workflows().Agents(ctx)
	cat := graph.Catalog{Agents: map[string]bool{}}
	var names []string
	for _, a := range as {
		cat.Agents[a.Name], names = true, append(names, a.Name)
		if a.MoveRole != "" {
			cat.Agents[a.MoveRole] = true
		}
	}
	return cat, names, err
}

// check runs every rule a save must pass: Validate with the catalog, then, for every project bound to the workflow (wid 0: none), Bind and the board rule. A template is bound by no project,
// so its save is Validate only; a project's own workflow is bound by its owner alone, so its save checks that one project and no other project's gates change (design fn-projenv 11).
func check(ctx context.Context, r wf.Repos, g *graph.Graph, wid int64, asked map[string]wf.Offer) ([]graph.Finding, []string, error) {
	cat, _, err := catalog(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	out := graph.Check(g, cat)
	if wid == 0 {
		return out, nil, nil
	}
	f, ps, err := r.Binding().Check(ctx, g, wid, asked)
	return append(out, f...), ps, err
}

// saveVersion is THE write of a workflow version: on the locked workflow row it refuses a save made on an older version (it would put that version's graph back over the one saved
// meanwhile), refuses an unchanged graph, checks every rule, adds version max+1, moves current_version_id and writes the history row. A card pinned to an older version keeps it.
func (s *Service) saveVersion(ctx context.Context, r wf.Repos, x *wf.Workflow, e edit) (int, error) {
	if e.Base != x.VersionID {
		return 0, wf.Refusal{Stale: true, Text: fmt.Sprintf("Not saved: version %d was saved meanwhile. Reload to see it, then make your change again.", x.Version)}
	}
	b, cg, err := wf.Canonical(e.G)
	if err != nil {
		return 0, err
	}
	if x.G != nil {
		if old, _, _ := wf.Canonical(x.G); string(old) == string(b) {
			return 0, wf.Refusal{Text: "Nothing changed: version " + fmt.Sprint(x.Version) + " is this graph already."}
		}
	}
	f, _, err := check(ctx, r, cg, x.ID, e.Asked)
	if err != nil {
		return 0, err
	}
	if len(f) > 0 {
		return 0, wf.Refusal{Text: fmt.Sprintf("Not saved: the workflow breaks %d rule(s).", len(f)), Findings: f}
	}
	note := strings.TrimSpace(e.Note)
	if note == "" {
		note = "saved in the designer"
	}
	vid, ver, err := r.Workflows().AddVersion(ctx, x.ID, b, cg.SHA256, note, e.By, e.Template)
	if err != nil {
		return 0, err
	}
	before, _ := json.Marshal(map[string]any{"version": x.Version, "version_id": x.VersionID})
	after, _ := json.Marshal(map[string]any{"version": ver, "version_id": vid, "sha256": cg.SHA256})
	return ver, r.History().Record(ctx, integrations.HistoryEntry{Actor: e.By, Kind: "config", Action: e.Action, Summary: fmt.Sprintf("workflow %s: version %d (%s)", x.Slug, ver, note),
		Link: "/workflows/" + x.Slug + "/versions", Before: before, After: after})
}

// write is every save of an existing workflow (canvas, moves, restore, update): ask the bound projects' connectors first, then, in one unit on the locked workflow row, build the graph from the
// current version and save it. It returns the new version, and the graph it tried (for a refusal to show).
func (s *Service) write(ctx context.Context, slug string, e edit, build func(wf.Repos, *wf.Workflow) (*graph.Graph, error)) (int, *graph.Graph, error) {
	rd := s.UoW.Read()
	pre, err := rd.Workflows().Current(ctx, slug, false)
	if err != nil {
		return 0, nil, err
	}
	slugs, err := rd.Binding().Bound(ctx, pre.ID)
	if err != nil {
		return 0, nil, err
	}
	e.Asked = s.Ask.Ask(ctx, slugs)
	var ver int
	var sent *graph.Graph
	err = s.UoW.Do(ctx, func(ctx context.Context, r wf.Repos) error {
		x, err := r.Workflows().Current(ctx, slug, true)
		if err != nil {
			return err
		}
		if e.G, err = build(r, &x); err != nil {
			return err
		}
		sent = e.G
		ver, err = s.saveVersion(ctx, r, &x, e)
		return err
	})
	if err == nil && s.Saved != nil {
		s.Saved(ctx)
	}
	return ver, sent, err
}

// Save writes the graph as the next version of the version it was loaded on (base), after the same checks as Validate.
func (s *Service) Save(ctx context.Context, by contract.ActorID, slug string, base int64, note string, g *graph.Graph) (int, error) {
	if err := needActor(by); err != nil {
		return 0, err
	}
	ver, _, err := s.write(ctx, slug, edit{Base: base, Note: note, Action: "workflow.saved", By: int64(by)},
		func(wf.Repos, *wf.Workflow) (*graph.Graph, error) { return g, nil })
	return ver, err
}

// Validate runs the rules a save runs (the graph's own; for every bound project Bind and the board rule) and writes nothing. It asks the projects' connectors.
func (s *Service) Validate(ctx context.Context, slug string, g *graph.Graph) (Checked, error) {
	rd := s.UoW.Read()
	x, err := rd.Workflows().Current(ctx, slug, false)
	if err != nil {
		return Checked{}, err
	}
	_, cg, err := wf.Canonical(g)
	if err != nil {
		return Checked{}, wf.Refusal{Text: err.Error()}
	}
	slugs, err := rd.Binding().Bound(ctx, x.ID)
	if err != nil {
		return Checked{}, err
	}
	f, bound, err := check(ctx, rd, cg, x.ID, s.Ask.Ask(ctx, slugs))
	if err != nil {
		return Checked{}, err
	}
	sort.SliceStable(f, func(i, j int) bool { return f[i].Node != "" && f[j].Node == "" })
	return Checked{Findings: f, Bound: bound, SHA256: cg.SHA256}, nil
}

// SaveMoves replaces one role's moves with the ticked cells ("from>to", in the board's order) and saves the graph as the next version of the one the form was drawn on. It returns the graph it
// tried, for a refusal to show.
func (s *Service) SaveMoves(ctx context.Context, by contract.ActorID, slug string, base int64, role string, ticked []string) (int, *graph.Graph, error) {
	if err := needActor(by); err != nil {
		return 0, nil, err
	}
	role = strings.TrimSpace(role)
	return s.write(ctx, slug, edit{Base: base, Note: "who may move: " + role, Action: "workflow.moves", By: int64(by)}, func(_ wf.Repos, x *wf.Workflow) (*graph.Graph, error) {
		if x.G == nil || role == "" {
			return nil, wf.Refusal{Text: "Pick a role first."}
		}
		on := map[string]bool{}
		for _, k := range ticked {
			on[k] = true
		}
		l := [][2]string{}
		for _, a := range x.G.Stages() {
			for _, b := range x.G.Stages() {
				if a.Key != b.Key && on[a.Key+">"+b.Key] {
					l = append(l, [2]string{a.Key, b.Key})
				}
			}
		}
		b, _ := x.G.MarshalIndent()
		g, err := graph.Parse(b) // a copy: the loaded graph stays what the version holds
		if err != nil {
			return nil, err
		}
		if g.Moves == nil {
			g.Moves = map[string][][2]string{}
		}
		g.Moves[role] = l
		return g, nil
	})
}

// Restore saves version n's graph as the newest version, through the same checks as any save (a rule that holds now may not have held then).
func (s *Service) Restore(ctx context.Context, by contract.ActorID, slug string, base int64, n int) (int, error) {
	if err := needActor(by); err != nil {
		return 0, err
	}
	ver, _, err := s.write(ctx, slug, edit{Base: base, Note: fmt.Sprintf("restored version %d", n), Action: "workflow.restored", By: int64(by)}, func(r wf.Repos, x *wf.Workflow) (*graph.Graph, error) {
		g, err := r.Workflows().VersionGraph(ctx, x.ID, n)
		if err == nil && g == nil {
			err = wf.Refusal{Text: fmt.Sprintf("There is no version %d.", n)}
		}
		return g, err
	})
	return ver, err
}

// UpdateFromTemplate replaces the project's own workflow with the template's current version, as a new version of it, recording the template version it came from. base is the project version
// the screen showed and tbase the template version it showed: either saved meanwhile refuses (the owner confirmed a diff that is no longer the one that would be applied). It returns the
// slug of the project's workflow.
func (s *Service) UpdateFromTemplate(ctx context.Context, by contract.ActorID, project, pick string, base, tbase int64) (int, string, error) {
	if err := needActor(by); err != nil {
		return 0, "", err
	}
	rd := s.UoW.Read().Workflows()
	ws, ok, err := rd.OfProject(ctx, project)
	if err != nil || !ok {
		return 0, "", errOr(err, wf.ErrNoProject)
	}
	tv, _ := rd.VersionNo(ctx, tbase) // the number of the template version the screen showed; the build below refuses when it is no longer the current one
	ver, _, err := s.write(ctx, ws, edit{Base: base, Template: tbase, Action: "workflow.from_template", By: int64(by), Note: fmt.Sprintf("from template %s v%d", pick, tv)},
		func(r wf.Repos, _ *wf.Workflow) (*graph.Graph, error) {
			t, err := r.Workflows().Current(ctx, pick, false)
			if errors.Is(err, wf.ErrNoWorkflow) || (err == nil && t.Kind != "template") {
				return nil, wf.Refusal{Text: "There is no template " + pick + "."}
			} else if err != nil {
				return nil, err
			}
			if t.G == nil {
				return nil, wf.Refusal{Text: "The template " + pick + " has no saved version."}
			}
			if t.VersionID != tbase {
				return nil, wf.Refusal{Stale: true, Text: fmt.Sprintf("Not updated: the template %s is at version %d now. Look at the changes again, then confirm.", pick, t.Version)}
			}
			return t.G, nil
		})
	return ver, ws, err
}

func errOr(err, def error) error {
	if err != nil {
		return err
	}
	return def
}

// New makes a new template whose version 1 is the current graph of `from` (a template or a project's own workflow: Duplicate), or the empty graph when from is "", and returns its slug (given,
// or made from the name). Nothing runs it until a project is made from it or updated from it (design fn-projenv 11).
func (s *Service) New(ctx context.Context, by contract.ActorID, slug, name, from string) (string, error) {
	if err := needActor(by); err != nil {
		return "", err
	}
	slug, name, err := wf.NewName(slug, name)
	if err != nil {
		return "", err
	}
	return slug, s.UoW.Do(ctx, func(ctx context.Context, r wf.Repos) error {
		g, note, action := (*graph.Graph)(nil), "a new workflow", "workflow.created"
		if from != "" {
			x, err := r.Workflows().Current(ctx, from, false)
			if err != nil {
				return err
			}
			if x.G == nil {
				return wf.Refusal{Text: "This workflow has no version to copy."}
			}
			g, note, action = x.G, fmt.Sprintf("duplicate of %s version %d", x.Slug, x.Version), "workflow.duplicated"
		} else if g, err = graph.Parse([]byte(wf.EmptyGraph)); err != nil {
			return err
		}
		id, ok, err := r.Workflows().Create(ctx, slug, name)
		if err != nil {
			return err
		}
		if !ok {
			return wf.Refusal{Text: "The name " + slug + " is taken."}
		}
		_, err = s.saveVersion(ctx, r, &wf.Workflow{ID: id, Slug: slug, Name: name}, edit{G: g, Note: note, Action: action, By: int64(by)})
		return err
	})
}
