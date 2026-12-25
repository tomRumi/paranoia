package gate

import (
	"fmt"
	"testing"

	"agent_orchestrator/ci/engine/rules"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// The move table's projects tick no move out of the Backlog for the deputy-owner, so M21 refuses everything it does by itself and hides what else holds it (card PAR-136).
// Here the workflow ticks Backlog to Refinement and the card is in the order: each thing that holds the deputy-owner is the only one, beside the control where nothing does.

type runCase struct {
	name string
	run  rules.Run
	set  func(w *World, card int64) // makes the world and the card as `run` says
}

func runCases() []runCase {
	sql := func(q string) func(*World, int64) { return func(w *World, _ int64) { w.X(q) } }
	return []runCase{
		{"nothing holds it", rules.Run{}, func(*World, int64) {}},
		{"paused", rules.Run{Paused: true}, sql(`INSERT INTO ao.project_runs(project_id,paused) SELECT id,true FROM ao.projects`)},
		{"stopped", rules.Run{Stopped: true}, sql(`INSERT INTO ao.project_runs(project_id,stopped) SELECT id,'blocked twice' FROM ao.projects`)},
		{"project switched off", rules.Run{Inactive: true}, sql(`UPDATE ao.projects SET active=false`)},
		{"no order", rules.Run{NoOrder: true, OutsideOrder: true}, sql(`UPDATE ao.cards SET run_position=NULL`)},
		{"not in the order", rules.Run{OutsideOrder: true}, func(w *World, card int64) {
			w.X(`UPDATE ao.cards SET run_position=NULL WHERE id=$1`, card)
			w.X(`UPDATE ao.cards SET run_position=1000000 WHERE id=$1`, w.NewCard("the one in the order"))
		}},
		{"no free place", rules.Run{NoPlace: true}, func(w *World, _ int64) {
			w.WalkTo(w.NewCard("holder"), "n6", "running")
			w.X(`UPDATE ao.projects SET wip_limit=1`)
		}},
	}
}

func runTable(t *testing.T, g *rules.Graph, hits map[string]int, mismatches *[]string) {
	backlog, blocked := g.Implicit["backlog"].Key, g.Implicit["blocked"].Key
	stage := g.StageOf("n3")
	ticked := *g
	ticked.Moves = map[string][][2]string{}
	for role, m := range g.Moves {
		ticked.Moves[role] = m
	}
	ticked.Moves["deputy-owner"] = append(append([][2]string{}, g.Moves["deputy-owner"]...), [2]string{backlog, stage})

	// capped is a card Blocked in its first stage by the engine
	capped := func(w *World) (int64, rules.Position) {
		id := w.NewCard("pos")
		w.WalkTo(id, "n3", "running")
		w.Finish(id, fakes.Exit{Code: 15})
		w.Settle()
		return id, rules.Position{Column: blocked, Node: "n3", BlockedIn: stage, Passed: ledgerBefore(g, "n3").Copy(), Placement: w.View(id).Placement}
	}
	idle := func(w *World) (int64, rules.Position) {
		return w.NewCard("pos"), rules.Position{Column: backlog, Passed: map[string]bool{}}
	}
	type on struct {
		name  string
		build func(*World) (int64, rules.Position)
		kind  string
		to    string
		run   rules.Run
		set   func(*World, int64)
	}
	var list []on
	for _, c := range runCases() {
		list = append(list,
			on{c.name + ": start", idle, "move", stage, c.run, c.set},
			on{c.name + ": re-run", capped, "rerun", "", c.run, c.set},
			on{c.name + ": Blocked to its stage", capped, "move", stage, c.run, c.set})
	}
	// the owner's stop and a waiting Decision are states of the card, not of the project
	byHand := func(w *World) (int64, rules.Position) {
		id, p := capped(w)
		for _, to := range []string{stage, blocked} {
			if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: to, Reason: "stop this"}); err != nil {
				w.T.Fatalf("the owner's move to %s: %v", to, err)
			}
			w.Settle()
		}
		v := w.View(id)
		p.Node, p.Placement = v.Node, v.Placement
		return id, p
	}
	filed := func(w *World) (int64, rules.Position) {
		id, p := capped(w)
		w.X(`INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,status,raised_by) SELECT 'filed:'||id, project_id, id, 'choice', 'which colour?', 'waiting', created_by FROM ao.cards WHERE id=$1`, id)
		w.X(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,decision_id) SELECT 'filed:'||id,'decision',card_id,raised_by,title,'',id FROM ao.decisions WHERE card_id=$1`, id)
		p.Filed = true
		return id, p
	}
	none := func(*World, int64) {}
	for _, c := range []struct {
		name  string
		build func(*World) (int64, rules.Position)
		run   rules.Run
	}{{"the owner blocked it", byHand, rules.Run{OwnerStopped: true}}, {"an agent's Decision waits", filed, rules.Run{}}} {
		list = append(list, on{c.name + ": re-run", c.build, "rerun", "", c.run, none}, on{c.name + ": Blocked to its stage", c.build, "move", stage, c.run, none})
	}

	for _, x := range list {
		for _, asked := range []bool{false, true} {
			w := NewWorld(t, Options{WipLimit: 50, MaxAgents: 50})
			// a saved version is immutable: the tick is a new one, made before any card is placed
			w.X(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
				SELECT w.id, cur.version+1, jsonb_set(cur.graph::jsonb, '{moves,deputy-owner}', (cur.graph::jsonb #> '{moves,deputy-owner}') || jsonb_build_array(jsonb_build_array($1::text,$2::text))), cur.graph_sha256, 'test tick', cur.created_by
				FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE p.slug=$3 RETURNING id, workflow_id)
				UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`, backlog, stage, Project)
			card, p := x.build(w)
			w.X(`UPDATE ao.cards SET run_position=1 WHERE id=$1`, card)
			x.set(w, card)
			cell := rules.Cell{Pos: p, Kind: x.kind, Role: "deputy-owner", Asked: asked, Run: x.run, To: x.to, Reason: "because", SeesNode: p.Node}
			cmd := contract.Command{Kind: x.kind, Card: card, ToStage: x.to, Node: p.Node, Reason: "because", Asked: asked}
			exp := ticked.Expect(cell)
			for _, r := range exp.Rules {
				hits[r]++
			}
			before := w.View(card)
			_, err := w.Cmd(Who{"deputy-owner", false, w.Member}, cmd)
			w.Settle()
			label := fmt.Sprintf("[ticked] %s (asked=%v)", x.name, asked)
			switch {
			case (err == nil) != exp.Permit:
				*mismatches = append(*mismatches, fmt.Sprintf("%s: the rules say permit=%v %v, the engine answered %v", label, exp.Permit, exp.Rules, err))
			case !exp.Permit && fmt.Sprint(before) != fmt.Sprint(w.View(card)):
				*mismatches = append(*mismatches, fmt.Sprintf("%s: M12 a refused command changed the card: before %s after %s", label, before, w.View(card)))
			}
			if vs := w.Check(); len(vs) > 0 {
				*mismatches = append(*mismatches, fmt.Sprintf("%s: invariant broken: %s", label, vs[0]))
			}
			w.Close()
		}
	}
}
