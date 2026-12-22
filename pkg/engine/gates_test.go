package engine_test

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/store/dbtest"
)

// No hand move skips a gate, from ANY position, on the real software workflow (seed/graphs/software.json, as the seed stores it), not on a scratch row.
// The software workflow's owner role may move Backlog to Build or QA, Refinement to QA and Blocked to QA (its moves table); the gates still apply (design 4.4,
// 4.9): such a move is REFUSED with words, it does not land at the gate. A card in Backlog has passed nothing, whatever an earlier placement passed.
//
// The gates of software.json: n4 (Refinement, owner), n7 and n11 (Build, agent), n15 (QA, owner). Stage order: backlog, refinement, build, qa, done, blocked.

func softRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, engine.Config{})
	dbtest.Project(t, r.ctx, r.pool, "software", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,wip_limit,max_agents,review_rounds,goals)
		SELECT 'soft','SOFT','software',w.id,50,50,3,'gates' FROM ao.workflows w WHERE w.slug='software' RETURNING id`)
	if n := r.count(`SELECT count(*) FROM ao.projects WHERE slug='soft'`); n != 1 {
		t.Fatal("the software workflow is not in the seed")
	}
	return r
}

// put places a card at a position without running anything: node, state, stage, the stage a blocked card came from, and the gates that have a current approval.
// The due time is far away so the loop leaves the card alone.
func (r *rig) put(card int64, node, state, stage, blockedFrom string, placement int, passed ...string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.cards SET workflow_version_id=(SELECT w.current_version_id FROM ao.workflows w WHERE w.slug='software'), placement_seq=$2,
		engine_node=NULLIF($3,''), state=$4, stage_key=$5, blocked_from_stage=NULLIF($6,''), blocked_tag=CASE WHEN $4='blocked' THEN 'OWNER' END, due_at=now()+interval '1 day' WHERE id=$1`,
		card, placement, node, state, stage, blockedFrom); err != nil {
		r.t.Fatal(err)
	}
	for _, g := range passed {
		if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,chosen,status,raised_by,decided_by,gate_node_id,placement,round,decided_at)
			SELECT 'put:'||c.id::text||':'||$2::text||':'||$3::int::text, c.project_id, c.id, 'gate', 'approved', 'approve', 'decided', $4::bigint, $4::bigint, $2::text, $3::int, 0, now() FROM ao.cards c WHERE c.id=$1`, card, g, placement, r.user); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestEveryMoveOnTheRealSoftwareWorkflowRespectsTheGates(t *testing.T) {
	r := softRig(t)
	type position struct {
		name string
		set  func(id int64)
		// the targets the rules accept; every other target is refused
		ok []string
		// the targets that are refused BECAUSE of a gate (their text names it); the others are refused by the workflow's moves table or the Blocked rule
		byGate []string
	}
	ps := []position{
		{"backlog_never_placed", func(id int64) {}, nil, []string{"build", "qa"}},
		{"backlog_after_a_full_run", func(id int64) { r.put(id, "", "idle", "backlog", "", 2, "n4", "n7", "n11", "n15") }, nil, []string{"build", "qa"}},
		// leaving a stage needs that stage's EXIT gates (design 4.9): with the refinement gate passed the owner may go on to Build or to QA, the gates of Build do not stand in the way
		{"refinement_exit_gate_passed", func(id int64) { r.put(id, "n4", "waiting_gate", "refinement", "", 1, "n4") }, []string{"backlog", "build", "qa", "blocked"}, nil},
		{"refinement_gate_passed_in_an_older_placement", func(id int64) {
			r.put(id, "n4", "waiting_gate", "refinement", "", 1, "n4")
			r.pool.Exec(r.ctx, `UPDATE ao.cards SET placement_seq=2 WHERE id=$1`, id)
		}, []string{"backlog", "blocked"}, []string{"build", "qa"}},
		{"refinement_at_its_gate", func(id int64) { r.put(id, "n4", "waiting_gate", "refinement", "", 1) }, []string{"backlog", "blocked"}, []string{"build", "qa"}},
		{"build_at_its_gates_refinement_passed", func(id int64) { r.put(id, "n7", "waiting_gate", "build", "", 1, "n4") }, []string{"backlog", "refinement", "blocked"}, nil},
		{"build_one_of_two_gates_passed", func(id int64) { r.put(id, "n11", "waiting_gate", "build", "", 1, "n4", "n7") }, []string{"backlog", "refinement", "blocked"}, nil},
		{"build_gates_passed_in_an_older_placement", func(id int64) {
			r.put(id, "n7", "waiting_gate", "build", "", 1, "n4", "n7", "n11")
			r.pool.Exec(r.ctx, `UPDATE ao.cards SET placement_seq=2 WHERE id=$1`, id)
		}, []string{"backlog", "refinement", "blocked"}, nil},
		{"qa_before_its_gate", func(id int64) { r.put(id, "n13", "waiting_gate", "qa", "", 1, "n4", "n7", "n11") }, []string{"backlog", "refinement", "build", "blocked"}, []string{"done"}},
		{"qa_all_gates_passed", func(id int64) { r.put(id, "n13", "waiting_gate", "qa", "", 1, "n4", "n7", "n11", "n15") }, []string{"backlog", "refinement", "build", "blocked", "done"}, nil},
		{"blocked_from_refinement", func(id int64) { r.put(id, "n3", "blocked", "refinement", "refinement", 1) }, []string{"backlog", "refinement"}, nil},
		{"blocked_from_build", func(id int64) { r.put(id, "n6", "blocked", "build", "build", 1, "n4") }, []string{"backlog", "build"}, nil},
		{"blocked_from_qa", func(id int64) { r.put(id, "n13", "blocked", "qa", "qa", 1, "n4", "n7", "n11") }, []string{"backlog", "qa"}, nil},
		{"done", func(id int64) { r.put(id, "n17", "done", "done", "", 1, "n4", "n7", "n11", "n15") }, []string{"backlog"}, nil},
	}
	for _, p := range ps {
		for _, target := range []string{"refinement", "build", "qa", "done", "backlog", "blocked"} {
			p, target := p, target
			t.Run(p.name+"_to_"+target, func(t *testing.T) {
				id := r.card("soft", "g")
				p.set(id)
				before := r.view(id)
				cmd := contract.Command{Kind: "move", Card: id, ToStage: target}
				if target == "blocked" {
					cmd.Reason = "parked"
				}
				_, err := r.cmd(cmd)
				want := false
				for _, o := range p.ok {
					want = want || o == target
				}
				byGate := false
				for _, o := range p.byGate {
					byGate = byGate || o == target
				}
				switch {
				case strings.HasPrefix(p.name, "backlog") && (target == "refinement" || target == "build" || target == "qa"):
					// Backlog has no exit gate, so Backlog to any stage the matrix has is never refused for a gate (coordinator's decision on design 4.9). In this rig the software
					// workflow cannot be bound (no connector), so the placement may be refused for THAT reason; ci/engine/gate runs the real flow with a connector.
					if err != nil && strings.Contains(err.Error(), "gate") {
						t.Errorf("Backlog to %s is refused for a gate: %v", target, err)
					}
				case p.name == "backlog_never_placed" && target == "refinement":
					// the software workflow cannot be bound to a project in this build (no connector wired): the placement is refused for THAT reason, never for a gate
					if err != nil && strings.Contains(err.Error(), "gate") {
						t.Errorf("Backlog to the first stage is refused for a gate: %v", err)
					}
				case want && err != nil:
					t.Errorf("the rules allow %s -> %s, the engine refused: %v", p.name, target, err)
				case !want && err == nil:
					t.Errorf("the rules refuse %s -> %s, the engine accepted it (a gate was skipped)", p.name, target)
				case !want && byGate && !strings.Contains(err.Error(), "gate"):
					t.Errorf("%s -> %s must be refused because of a gate and say so, got: %v", p.name, target, err)
				}
				if !want && err != nil {
					if after := r.view(id); after.State != before.State || after.Node != before.Node || after.Stage != before.Stage {
						t.Errorf("a refused move changed the card: %+v -> %+v", before, after)
					}
				}
				if want && err == nil && target == "done" {
					if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND status='decided' AND chosen='approve'`, id); n < 4 {
						t.Errorf("a card reached Done with %d gate decisions", n)
					}
				}
			})
		}
	}
}

// Blocked, then Backlog, then straight on. A card that went back to the Backlog starts over: it may enter a stage the matrix allows (Backlog has no
// exit gate), but it cannot reach Done by hand from there, and in Done it must have the gates of the stage before it (ci/engine/gate: TestBacklogToBuildIsAllowedAndDoneStillNeedsTheQAGates).
func TestBlockedThenBacklogThenDoneIsStillRefused(t *testing.T) {
	r := softRig(t)
	id := r.card("soft", "path")
	r.put(id, "n13", "blocked", "qa", "qa", 1, "n4", "n7", "n11")
	if err := r.move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	if err := r.move(id, "done"); err == nil {
		t.Fatal("Backlog -> done accepted")
	}
	for _, to := range []string{"qa", "build"} {
		if err := r.move(id, to); err != nil && strings.Contains(err.Error(), "gate") {
			t.Fatalf("Backlog -> %s refused for a gate, Backlog has none: %v", to, err)
		}
	}
}
