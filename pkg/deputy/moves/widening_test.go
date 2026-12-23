package moves_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/actions"
	"agent_orchestrator/pkg/deputy/moves"
	deputytools "agent_orchestrator/pkg/deputy/tools"
	"agent_orchestrator/pkg/graph"
	prsvc "agent_orchestrator/pkg/service/projects"
	wfsvc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
)

// A workflow change by the deputy-owner that widens its own rights waits for the owner's Do it, whatever the switches say (PAR-121 A13): its own tool calls, in a plain chat run.

type widen struct {
	*gate
	wf   *wfsvc.Service
	s    *deputytools.Server
	ps   *deputy.Proposals
	run  int64
	chat int64
	slug string // the demo project's workflow
}

func (r *rig) widening() *widen {
	r.t.Helper()
	g := r.gateway()
	b := wfbind.Binder{DB: r.pool}
	w := &widen{gate: g, wf: &wfsvc.Service{UoW: b.Unit(), Ask: b}}
	pb := wfbind.ProjectBinder{DB: r.pool}
	s := actions.Services{Workflows: w.wf, Projects: &prsvc.Service{UoW: pb.Unit(), Connectors: pb}, Cards: &store.Cards{DB: r.pool}, Moves: moves.Cards{Engine: r.eng, Pool: r.pool}}
	g.g.Actions, g.g.Policy = actions.Registry(s), actions.PolicyOf(s)
	if err := g.set.SetDeputyMay(r.ctx, contract.ActorID(r.user), "workflows", true); err != nil {
		r.t.Fatal(err)
	}
	g.cardsClass(true)
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, r.user).Scan(&w.chat); err != nil {
		r.t.Fatal(err)
	}
	var err error
	if w.run, _, err = (&chat.Runner{DB: r.pool}).Insert(r.ctx, chat.Turn{Kind: "chat", RunKey: "chat:w:1", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-w", ChatID: w.chat, Message: "x"}); err != nil {
		r.t.Fatal(err)
	}
	w.ps = &deputy.Proposals{DB: r.pool}
	w.s = deputytools.New(deputytools.Deps{DB: r.pool, Actions: g.g, Hold: w.ps.Propose,
		Who: func(context.Context, int64) (deputy.Caller, error) {
			return deputy.Caller{RunID: w.run, Kind: "chat"}, nil
		},
		ActorID: func(context.Context) (contract.ActorID, error) { return g.do, nil }}, "tok")
	w.ps.Exec = w.s.Execute
	if w.slug, err = w.wf.ProjectWorkflow(r.ctx, "demo"); err != nil {
		r.t.Fatal(err)
	}
	return w
}

func (w *widen) call(action string, in map[string]any) (string, error) {
	raw, _ := json.Marshal(map[string]any{"action": action, "input": in})
	return w.s.Call(w.r.ctx, w.run, "act", string(raw))
}

// now is the workflow's graph (a copy to edit), its base and its version number.
func (w *widen) now() (*graph.Graph, int64, int) {
	w.r.t.Helper()
	x, err := w.wf.Workflow(w.r.ctx, w.slug)
	if err != nil {
		w.r.t.Fatal(err)
	}
	b, _ := x.G.MarshalIndent()
	g, err := graph.Parse(b)
	if err != nil {
		w.r.t.Fatal(err)
	}
	return g, x.VersionID, x.Version
}

// held: the call saved nothing and waits with the words for the owner.
func (w *widen) held(action string, in map[string]any, words string) deputy.Proposal {
	w.r.t.Helper()
	_, _, before := w.now()
	out, err := w.call(action, in)
	if err != nil || !strings.Contains(out, deputy.HeldWords) || !strings.Contains(out, words) {
		w.r.t.Fatalf("%s: %q %v, want it held with %q", action, out, err, words)
	}
	if _, _, after := w.now(); after != before {
		w.r.t.Fatalf("%s: held, yet version %d became %d", action, before, after)
	}
	pend, err := w.ps.Pending(w.r.ctx, w.chat)
	if err != nil || len(pend) == 0 {
		w.r.t.Fatalf("%s: no proposal waits (%v)", action, err)
	}
	p := pend[len(pend)-1]
	if !strings.Contains(p.Full(), words) || !strings.Contains(p.Line(), words) {
		w.r.t.Errorf("%s: the owner is shown %q / %q, without %q", action, p.Line(), p.Full(), words)
	}
	return p
}

func (w *widen) saved(action string, in map[string]any) {
	w.r.t.Helper()
	_, _, before := w.now()
	out, err := w.call(action, in)
	if _, _, after := w.now(); err != nil || strings.Contains(out, deputy.HeldWords) || after != before+1 {
		w.r.t.Fatalf("%s: %q %v (version %d to %d), want it saved", action, out, err, before, after)
	}
}

func errOf(_ string, err error) error { return err }

func ownerGate(g *graph.Graph) *graph.Node {
	for i := range g.Nodes {
		if g.Nodes[i].Type == graph.Gate && g.Nodes[i].Cfg.Gate == "owner" {
			return &g.Nodes[i]
		}
	}
	return nil
}

func TestAWorkflowChangeThatWidensTheDeputyOwnersRightsWaitsForDoIt(t *testing.T) {
	r := newRig(t)
	w := r.widening()
	moves := func(base int64, ticked ...string) map[string]any {
		return map[string]any{"slug": w.slug, "base": base, "role": "deputy-owner", "ticked": append([]string{}, ticked...)}
	}
	id := r.card("demo", "ready")
	start := map[string]any{"card": r.keyOf(id), "stage": "build", "reason": "triaged"}

	// a new tick: held, and the move it would have opened stays refused
	_, base, _ := w.now()
	p := w.held("workflows_save_moves", moves(base, "backlog>build"), "may move a card from Backlog to Build")
	refusedWith(t, errOf(w.call("moves_move", start)), "Backlog")

	// the owner's Do it applies it
	if _, err := w.ps.DoIt(r.ctx, p.ID, w.chat, r.user); err != nil {
		t.Fatal(err)
	}
	g, base, ticked := w.now()
	if len(g.Moves["deputy-owner"]) != 1 {
		t.Fatalf("after Do it the row is %v", g.Moves["deputy-owner"])
	}

	// narrowing and an unrelated save run as before
	w.saved("workflows_save_moves", moves(base))
	g, base, _ = w.now()
	g.Moves["architect"] = [][2]string{{"backlog", "build"}}
	w.saved("workflows_save", map[string]any{"slug": w.slug, "base": base, "graph": g})

	// restoring the version that had the tick gives it back: held
	_, base, _ = w.now()
	w.held("workflows_restore", map[string]any{"slug": w.slug, "base": base, "n": ticked}, "may move a card from Backlog to Build")

	// the owner gate to "none": held
	g, base, _ = w.now()
	ownerGate(g).Cfg.Gate = "none"
	w.held("workflows_save", map[string]any{"slug": w.slug, "base": base, "graph": g}, "asks nobody")

	// a save over an older version is not compared, so it is not saved either
	refusedWith(t, errOf(w.call("workflows_save_moves", moves(base-1, "backlog>build"))), "Read it again")
}

func TestATemplateThatWidensTheDeputyOwnersRightsWaitsForDoIt(t *testing.T) {
	r := newRig(t)
	w := r.widening()
	out, err := w.call("workflows_new", map[string]any{"slug": "copy", "name": "Copy", "from": w.slug})
	if err != nil {
		t.Fatal(out, err)
	}
	demo := w.slug
	w.slug = "copy"
	_, base, _ := w.now()
	p := w.held("workflows_save_moves", map[string]any{"slug": "copy", "base": base, "role": "deputy-owner", "ticked": []string{"backlog>build"}}, "from Backlog to Build")
	if _, err := w.ps.DoIt(r.ctx, p.ID, w.chat, r.user); err != nil {
		t.Fatal(err)
	}
	_, tbase, _ := w.now()
	w.slug = demo
	_, base, _ = w.now()
	w.held("workflows_update_from_template", map[string]any{"project": "demo", "pick": "copy", "base": base, "template_base": tbase}, "from Backlog to Build")
}
