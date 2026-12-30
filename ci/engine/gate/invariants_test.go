package gate

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/ci/engine/invariants"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// gallery builds one database with a card in every kind of place the invariants talk about, by legitimate means only.
type gallery struct {
	W                                 *World
	Idle, AtGate, Running, Blocked    int64
	Done, Past, Review, Waiter, Round int64
	Parked, Question                  int64 // an agent asked the owner and ended its turn; the Inbox item of its question
}

func newGallery(t *testing.T) *gallery {
	w := NewWorld(t, Options{WipLimit: 3, MaxAgents: 8})
	g := &gallery{W: w}
	g.Idle = w.NewCard("idle")
	g.Done = w.NewCard("done")
	w.WalkTo(g.Done, "", "done")
	g.AtGate = w.NewCard("at gate")
	w.WalkTo(g.AtGate, "n4", "waiting_gate")
	g.Running = w.NewCard("running")
	w.WalkTo(g.Running, "n6", "running")
	g.Past = w.NewCard("past gates")
	w.WalkTo(g.Past, "n8", "running")
	g.Review = w.NewCard("review run")
	w.WalkTo(g.Review, "n7", "running")
	g.Waiter = w.NewCard("waits for wip") // three cards hold Build (Running, Past, Review): the limit is 3
	w.WalkTo(g.Waiter, "n5", "waiting_wip")
	g.Blocked = w.NewCard("blocked")
	w.WalkTo(g.Blocked, "n3", "running")
	w.Finish(g.Blocked, fakes.Exit{Code: 15})
	w.Settle()
	// rounds exceeded: the owner sends the work back at the refinement gate until the project's cap (2) is passed
	g.Round = w.NewCard("rounds")
	w.WalkTo(g.Round, "n4", "waiting_gate")
	for i := 0; i < 3; i++ {
		v := w.View(g.Round)
		if v.State != "waiting_gate" {
			break
		}
		if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: g.Round, Node: v.Node, Placement: v.Placement, Reason: "again"}); err != nil {
			t.Fatal(err)
		}
		w.Settle()
		if w.View(g.Round).State == "running" {
			w.FinishGolden(g.Round)
			w.Settle()
		}
	}
	if v := w.View(g.Round); v.State != "blocked" || w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting'`, g.Round) != 1 {
		t.Fatalf("the rounds card should be blocked with a waiting engine Decision: %s", v)
	}
	g.Parked, g.Question = parkedAt(w, "parked", "n3")
	// a hand move with a role, for the move invariants (Idle is untouched; this one is placed by hand)
	return g
}

func TestGalleryIsHealthy(t *testing.T) {
	g := newGallery(t)
	g.W.RequireHealthy("the gallery")
}

type corruption struct {
	inv string // the invariant that must report
	why string
	sql func(g *gallery) []string
}

func (g *gallery) ids() map[string]int64 {
	return map[string]int64{"idle": g.Idle, "gate": g.AtGate, "run": g.Running, "blocked": g.Blocked, "done": g.Done, "past": g.Past, "review": g.Review, "waiter": g.Waiter, "round": g.Round, "parked": g.Parked}
}

func sqlf(f string, a ...any) []string { return []string{fmt.Sprintf(f, a...)} }

// codeOnly makes the project a files project and takes the read away from the reviewer of the gallery's proposal approval.
func codeOnly(g *gallery) []string {
	return []string{`UPDATE ao.projects SET evidence='{"kind":"files"}'::jsonb`, fmt.Sprintf(`DELETE FROM ao.tool_calls WHERE run_id IN (SELECT id FROM ao.runs WHERE card_id=%d AND node_id='n7')`, g.Past)}
}

// historyf corrupts history, which is append-only by trigger: the corruption switches the guard off inside its own transaction, which is rolled back.
func historyf(f string, a ...any) []string {
	return []string{`ALTER TABLE ao.history DISABLE TRIGGER history_append_only`, fmt.Sprintf(f, a...)}
}

// waitsFor makes a gallery card one that waits for the other's place.
func waitsFor(g *gallery, card, other int64) string {
	return fmt.Sprintf(`UPDATE ao.cards SET state='ready', places=jsonb_build_object('placement', placement_seq, 'waiting', jsonb_build_array(jsonb_build_object('Card', '%s', 'File', 'a.go'))) WHERE id=%d`, g.W.View(other).Key, card)
}

// Each invariant has at least one corruption of a row that it must report. A checker that cannot fail proves nothing.
var corruptions = []corruption{
	{"run-env-is-the-projects", "a run recorded on another project's env", func(g *gallery) []string {
		return []string{`INSERT INTO ao.projects(slug,prefix,kind,workflow_id) SELECT 'mut-other','MUTO',kind,(SELECT id FROM ao.workflows WHERE slug='skeleton') FROM ao.projects WHERE slug='demo'`,
			`INSERT INTO ao.workflows(slug,name,kind,project_id) SELECT 'project-mut-other','mut-other','project',id FROM ao.projects WHERE slug='mut-other'`,
			`UPDATE ao.projects SET workflow_id=(SELECT id FROM ao.workflows WHERE slug='project-mut-other') WHERE slug='mut-other'`,
			`INSERT INTO ao.envs(name,kind,project_id) SELECT 'mut-other','project',id FROM ao.projects WHERE slug='mut-other'`,
			`INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,created_by) SELECT e.id,1,'x','sha256:x',(SELECT id FROM ao.actors LIMIT 1) FROM ao.envs e WHERE e.name='mut-other'`,
			fmt.Sprintf(`UPDATE ao.runs SET env_version_id=(SELECT ev.id FROM ao.env_versions ev JOIN ao.envs e ON e.id=ev.env_id WHERE e.name='mut-other') WHERE card_id=%d`, g.Running)}
	}},
	{"one-position", "node that the pinned graph does not have", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET engine_node='n99' WHERE id=%d`, g.Running) }},
	{"one-position", "stage that disagrees with the node", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET stage_key='qa' WHERE id=%d`, g.Running) }},
	{"one-position", "a state a gate node cannot have an agent in (running at an owner gate)", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET state='running' WHERE id=%d`, g.AtGate) }},
	{"one-position", "idle card that has a node", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET engine_node='n2' WHERE id=%d`, g.Idle) }},
	{"one-position", "done card with an open Decision", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,status,raised_by) SELECT 'mut-open-'||c.id, c.project_id, c.id, 'choice', 'late question', 'waiting', a.id FROM ao.cards c, ao.actors a WHERE c.id=%d AND a.kind='system' LIMIT 1`, g.Done)
	}},
	{"inbox-iff-gate-waits", "an agent's Decision with no Inbox item to answer it", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,status,raised_by) SELECT 'mut-noitem-'||c.id, c.project_id, c.id, 'choice', 'unanswerable', 'waiting', a.id FROM ao.cards c, ao.actors a WHERE c.id=%d AND a.kind='system' LIMIT 1`, g.Running)
	}},
	{"one-position", "done card without done_at", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET done_at=NULL WHERE id=%d`, g.Done) }},
	{"one-position", "blocked card that says nothing", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET state_detail='' WHERE id=%d`, g.Blocked) }},
	{"places-wait-one-way", "a card that has written waits for another one", func(g *gallery) []string { return []string{waitsFor(g, g.Past, g.Waiter)} }},
	{"places-wait-one-way", "two cards that wait for each other", func(g *gallery) []string {
		return []string{waitsFor(g, g.Waiter, g.AtGate), waitsFor(g, g.AtGate, g.Waiter)}
	}},

	{"one-position", "blocked card without a tag", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET blocked_tag=NULL WHERE id=%d`, g.Blocked) }},

	{"gate-needs-approval", "approvals voided under a card that is past the gates", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET status='superseded' WHERE card_id=%d AND kind='gate'`, g.Past)
	}},
	{"gate-decisions-allowed", "owner gate approved by a member", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET decided_by=%d WHERE card_id=%d AND gate_node_id='n15'`, g.W.Member, g.Done)
	}},
	{"gate-decisions-allowed", "agent gate approved with no approving verdict on record", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET result='{"verdict":"send_back"}' WHERE card_id=%d AND node_id IN ('n7')`, g.Past)
	}},
	{"gate-decisions-allowed", "the Refinement owner gate approved by the engine itself, on a card that has long been past it (the skipped-gate break)", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET decided_by=(SELECT id FROM ao.actors WHERE name='system') WHERE card_id=%d AND gate_node_id='n4'`, g.Done)
	}},
	{"gate-decisions-allowed", "a gate decision of an older placement made by someone who is not the owner", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET placement=0, decided_by=%d WHERE card_id=%d AND gate_node_id='n15'`, g.W.Member, g.Done)
	}},
	{"approval-has-evidence", "a reviewer's approval whose run made no tool call of its own", func(g *gallery) []string {
		return sqlf(`DELETE FROM ao.tool_calls WHERE run_id IN (SELECT id FROM ao.runs WHERE card_id=%d AND node_id='n7')`, g.Past)
	}},
	{"approval-has-evidence", "a reviewer's approval whose only calls are on a server that keeps notes (a recall is not a read of the target)", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,require_tools,keeps) VALUES ('target','http','http://x/mcp','gateway_allowlist','{}',true) ON CONFLICT (name) WHERE removed_at IS NULL DO UPDATE SET keeps=true`)
	}},
	{"approval-has-evidence", "a reviewer's approval of a code-only project on hand-written log lines alone", func(g *gallery) []string {
		return append(codeOnly(g), sqlf(`INSERT INTO ao.log_lines(run_id,seq,kind,text) SELECT id, s.n, 'tool', s.t FROM ao.runs, (VALUES (900001,'Bash {"command":"git diff"}'),(900002,'result ok')) s(n,t) WHERE card_id=%d AND node_id='n7'`, g.Past)...)
	}},
	{"approval-has-evidence", "a reviewer's approval of a code-only project on an attached file alone", func(g *gallery) []string {
		return append(codeOnly(g), sqlf(`INSERT INTO ao.evidence(card_id,run_id,kind,title,created_by) SELECT card_id,id,'reviewer_check','checks',%d FROM ao.runs WHERE card_id=%d AND node_id='n7'`, g.W.Owner, g.Past)...)
	}},
	{"approval-has-evidence", "a reviewer's approval of a code-only project on factory calls alone", func(g *gallery) []string {
		return append(codeOnly(g), sqlf(`INSERT INTO ao.tool_calls(run_id,server,tool,class,allowed,status) SELECT id,'factory','submit_result','write',true,'ok' FROM ao.runs WHERE card_id=%d AND node_id='n7'`, g.Past)...)
	}},
	{"approval-has-evidence", "a reviewer's approval that names no run", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET run_id=NULL WHERE card_id=%d AND gate_node_id='n7'`, g.Past)
	}},
	{"gate-needs-approval", "a card in Done without the approval of the QA gate", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET status='superseded' WHERE card_id=%d AND gate_node_id='n15'`, g.Done)
	}},
	{"gate-needs-approval", "approval of another placement", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET placement=7 WHERE card_id=%d AND kind='gate'`, g.Past)
	}},

	{"inbox-iff-gate-waits", "an agent's question still open on a card that was moved to Backlog", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title) VALUES ('q1','question',%d,%d,'x')`, g.Idle, g.W.Owner)
	}},
	{"inbox-iff-gate-waits", "a card that waits for the owner's answer with no question open", func(g *gallery) []string {
		return sqlf(`UPDATE ao.inbox_items SET status='archived' WHERE id=%d`, g.Question)
	}},
	{"inbox-iff-gate-waits", "the request closed while the gate waits", func(g *gallery) []string {
		return sqlf(`UPDATE ao.inbox_items SET status='resolved' WHERE card_id=%d AND kind='approval'`, g.AtGate)
	}},
	{"inbox-iff-gate-waits", "an open request for a card that does not wait", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title) VALUES ('x1','approval',%d,'n4',%d,'x')`, g.Running, g.W.Owner)
	}},
	{"inbox-iff-gate-waits", "two open requests for one gate", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,gate_node_id,from_actor,title) VALUES ('x2','approval',%d,'n4',%d,'x')`, g.AtGate, g.W.Owner)
	}},
	{"inbox-iff-gate-waits", "a question open on a card that is not blocked", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title) VALUES ('x3','failure',%d,%d,'x')`, g.Running, g.W.Owner)
	}},
	{"inbox-iff-gate-waits", "a waiting engine Decision whose question was closed", func(g *gallery) []string {
		return sqlf(`UPDATE ao.inbox_items SET status='resolved' WHERE card_id=%d AND kind='decision'`, g.Round)
	}},

	{"run-has-position", "a run for another node", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET node_id='n3' WHERE card_id=%d AND status='running'`, g.Running)
	}},
	{"run-has-position", "a running run under a card that is ready", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET state='ready' WHERE id=%d`, g.Running) }},
	{"run-has-position", "a running card whose run ended", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET status='failed', reason='x', ended_at=now(), slot_pool=NULL WHERE card_id=%d AND status='running'`, g.Running)
	}},
	{"run-has-position", "a live run on a card that is blocked", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET status='running', ended_at=NULL, started_at=now(), slot_pool='agents' WHERE card_id=%d`, g.Blocked)
	}},
	{"run-has-position", "a live run of an older placement", func(g *gallery) []string {
		return sqlf(`UPDATE ao.cards SET placement_seq=placement_seq+1 WHERE id=%d`, g.Running)
	}},

	{"one-running-step", "two live runs on one card", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.runs(run_key,kind,project_id,card_id,agent_id,node_id,stage_key,attempt,phase,status,mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name,slot_pool)
			SELECT run_key||'x',kind,project_id,card_id,agent_id,node_id,stage_key,attempt+1,phase,'starting',mode,agent_version_id,env_version_id,image_digest,harness_version_id,provider_id,model,effort,container_name||'x','agents' FROM ao.runs WHERE card_id=%d AND status='running'`, g.Running)
	}},

	{"history-records-moves", "a placement with no history row", func(g *gallery) []string {
		return sqlf(`UPDATE ao.cards SET placement_seq=placement_seq+1 WHERE id=%d`, g.Idle)
	}},
	{"history-records-moves", "an applied command with no history row", func(g *gallery) []string {
		return historyf(`DELETE FROM ao.history WHERE card_id=%d AND after->>'cmd' IS NOT NULL`, g.Done)
	}},
	{"history-records-moves", "a hand move that left no card.moved row (only another row carries its command)", func(g *gallery) []string {
		return historyf(`DELETE FROM ao.history WHERE card_id=%d AND action='card.moved'`, g.Running)
	}},
	{"history-records-moves", "a card in Done without the arrival in history", func(g *gallery) []string {
		return historyf(`DELETE FROM ao.history WHERE card_id=%d AND action='card.done'`, g.Done)
	}},
	{"history-records-moves", "an approval that left no history", func(g *gallery) []string {
		return historyf(`DELETE FROM ao.history WHERE card_id=%d AND action='gate.approved'`, g.Past)
	}},
	{"history-records-moves", "a blocked card that never says it was blocked", func(g *gallery) []string {
		return historyf(`DELETE FROM ao.history WHERE card_id=%d AND action='card.blocked'`, g.Blocked)
	}},

	{"history-records-moves", "two re-runs of a card for one image", func(g *gallery) []string {
		row := fmt.Sprintf(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,after) SELECT (SELECT id FROM ao.actors LIMIT 1),'card','card.rerun',project_id,id,'ran again','{"image":"sha256:x"}' FROM ao.cards WHERE id=%d`, g.Blocked)
		return []string{row, row}
	}},

	{"only-permitted-moves", "a move no role has", func(g *gallery) []string {
		return historyf(`UPDATE ao.history SET after=jsonb_set(after,'{stage}','"done"') WHERE action='card.moved' AND card_id=%d`, g.Running)
	}},
	{"only-permitted-moves", "a move by a role without that move", func(g *gallery) []string {
		return historyf(`UPDATE ao.history SET after=jsonb_set(after,'{role}','"tester"') WHERE action='card.moved' AND card_id=%d`, g.Running)
	}},
	{"only-permitted-moves", "leaving Blocked for a stage the card was not blocked in", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,before,after) SELECT %d,'card','card.moved',project_id,id,'moved',
			'{"stage":"blocked","gate_from":"build","state":"blocked","placement":1,"wfv":%d}', '{"stage":"refinement","cmd":"zz","role":"owner"}' FROM ao.cards WHERE id=%d`, g.W.Owner, g.W.wfv(g.Running), g.Blocked)
	}},
	{"only-permitted-moves", "a move forward past a gate with no approval", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,before,after) SELECT %d,'card','card.moved',project_id,id,'moved',
			'{"stage":"refinement","gate_from":"refinement","state":"ready","placement":99,"wfv":%d}', '{"stage":"build","cmd":"zz","role":"owner"}' FROM ao.cards WHERE id=%d`, g.W.Owner, g.W.wfv(g.Running), g.Idle)
	}},

	{"attempts-and-lease", "attempts over the cap", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET attempts=4 WHERE id=%d`, g.Running) }},
	{"attempts-and-lease", "a lease without an attempt", func(g *gallery) []string {
		return sqlf(`UPDATE ao.cards SET claimed_until=now()+interval '1 hour', attempts=0 WHERE id=%d`, g.Running)
	}},
	{"attempts-and-lease", "a card at rest that holds a lease", func(g *gallery) []string {
		return sqlf(`UPDATE ao.cards SET claimed_until=now(), attempts=1 WHERE id=%d`, g.Done)
	}},
	{"attempts-and-lease", "a negative round counter", func(g *gallery) []string {
		return sqlf(`UPDATE ao.cards SET rounds='{"n4":-1}' WHERE id=%d`, g.Running)
	}},

	{"slots-match-runs", "a live run holding no slot", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET slot_pool=NULL WHERE card_id=%d AND status='running'`, g.Running)
	}},
	{"slots-match-runs", "a finished run still holding a slot", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET slot_pool='agents' WHERE card_id=%d`, g.Done)
	}},
	{"slots-match-runs", "more live runs than the project allows", func(g *gallery) []string { return sqlf(`UPDATE ao.projects SET max_agents=1`) }},
	{"slots-match-runs", "more live runs than the box allows", func(g *gallery) []string {
		return sqlf(`UPDATE ao.settings SET value='1' WHERE key='max_agents_global'`)
	}},

	{"wip-holders", "WIP held by a card in Backlog", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET wip_held=true WHERE id=%d`, g.Idle) }},
	{"wip-holders", "a card inside Build that does not hold WIP", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET wip_held=false WHERE id=%d`, g.Running) }},
	{"wip-holders", "more holders than the limit", func(g *gallery) []string { return sqlf(`UPDATE ao.projects SET wip_limit=1`) }},
	{"wip-holders", "a waiter that also holds", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET wip_held=true WHERE id=%d`, g.Waiter) }},
	{"wip-holders", "WIP held in a stage that has none", func(g *gallery) []string {
		return sqlf(`UPDATE ao.cards SET wip_held=true WHERE id=%d`, g.AtGate)
	}},

	{"run-numbering", "an attempt number that skips", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET attempt=5 WHERE card_id=%d AND status='running'`, g.Running)
	}},
	{"run-numbering", "a run of a placement the card never had", func(g *gallery) []string { return sqlf(`UPDATE ao.cards SET placement_seq=0 WHERE id=%d`, g.Running) }},

	{"runs-tidy", "a live run with an end time", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET ended_at=now() WHERE card_id=%d AND status='running'`, g.Running)
	}},
	{"runs-tidy", "a running run that never started", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET started_at=NULL WHERE card_id=%d AND status='running'`, g.Running)
	}},
	{"runs-tidy", "a finished run without an end", func(g *gallery) []string {
		return sqlf(`UPDATE ao.runs SET ended_at=NULL WHERE card_id=%d AND status='ok'`, g.Done)
	}},

	{"effects-sane", "a restore point that did not verify but counts", func(g *gallery) []string {
		return sqlf(`UPDATE ao.effects SET output='{"verified":false}' WHERE kind='restore_point' AND status='done'`)
	}},
	{"effects-sane", "a publish whose restore points are older than the limit", func(g *gallery) []string {
		return sqlf(`UPDATE ao.effects SET ended_at=ended_at - interval '3 hours' WHERE kind='restore_point' AND card_id=%d`, g.Done)
	}},
	{"effects-sane", "a second publish key the owner never chose", func(g *gallery) []string {
		return sqlf(`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) SELECT key||':again1','publish','verify_first','started',project_id,card_id FROM ao.effects WHERE kind='publish' AND card_id=%d`, g.Done)
	}},
	{"effects-sane", "an effect that belongs to no card", func(g *gallery) []string { return sqlf(`UPDATE ao.effects SET card_id=NULL WHERE kind='publish'`) }},

	{"decisions-sane", "a decided gate with nobody who decided", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET decided_by=NULL WHERE card_id=%d AND kind='gate' AND gate_node_id='n4'`, g.Past)
	}},
	{"decisions-sane", "an engine Decision waiting on a card that is not blocked", func(g *gallery) []string {
		return sqlf(`UPDATE ao.decisions SET card_id=%d WHERE kind='engine' AND status='waiting'`, g.Running)
	}},
}

func (w *World) wfv(card int64) int64 {
	return int64(w.Int(`SELECT workflow_version_id FROM ao.cards WHERE id=$1`, card))
}

// TestEveryInvariantCanFail corrupts one row at a time (in a transaction that is rolled back) and requires the named invariant to report it.
func TestEveryInvariantCanFail(t *testing.T) {
	g := newGallery(t)
	w := g.W
	w.RequireHealthy("the gallery before any corruption")
	covered := map[string]int{}
	for _, c := range corruptions {
		c := c
		t.Run(c.inv+"/"+c.why, func(t *testing.T) {
			tx, err := w.Pool.Begin(w.Ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(w.Ctx)
			for _, s := range c.sql(g) {
				if _, err := tx.Exec(w.Ctx, s); err != nil {
					t.Fatalf("corruption does not apply: %v\n%s", err, s)
				}
			}
			vs, err := invariants.CheckTx(w.Ctx, tx, w.GS)
			if err != nil {
				t.Fatal(err)
			}
			var mine []string
			for _, v := range vs {
				if v.Invariant == c.inv {
					mine = append(mine, v.String())
				}
			}
			if len(mine) == 0 {
				t.Fatalf("the corruption %q was NOT reported by %s (reported by: %v)", c.why, c.inv, invariants.Names(vs))
			}
			t.Logf("reported: %s", strings.Join(mine[:1], ""))
		})
		covered[c.inv]++
	}
	var missing []string
	for _, inv := range invariants.All {
		if covered[inv.Name] == 0 {
			missing = append(missing, inv.Name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("invariants with no corruption that proves they can fail: %v", missing)
	}
	// and the database is still healthy: every corruption was rolled back
	w.RequireHealthy("after the corruptions were rolled back")
	t.Logf("%d invariants, %d corruptions, every one reported", len(invariants.All), len(corruptions))
	_ = pgx.ErrNoRows
}
