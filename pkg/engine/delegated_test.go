package engine_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
)

// The deputy-owner moves cards by the workflow's "Who may move what" table (role deputy-owner) and by nothing else, and some things it does not whatever the table says. demo and second
// both run the skeleton workflow (build, the owner gate n4, qa, done), each its own copy: a test ticks the copy it needs.

// tick replaces the deputy-owner's row of a project's workflow, before the engine has read that version.
func (r *rig) tick(project string, moves ...[2]string) {
	r.t.Helper()
	if moves == nil {
		moves = [][2]string{}
	}
	row, _ := json.Marshal(moves)
	// a saved version is immutable: the ticks are a new version of the project's workflow
	r.exec(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
		SELECT w.id, cur.version+1, jsonb_set(cur.graph::jsonb, '{moves,deputy-owner}', $2::jsonb, true), cur.graph_sha256, 'test ticks', cur.created_by
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE p.slug=$1 RETURNING id, workflow_id)
		UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`, project, string(row))
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

// deputy sends a command as the deputy-owner does.
// deputy is the deputy-owner acting on the owner's word; itself is it acting on its own.
func (r *rig) deputy(kind string, card int64, to, reason string) error {
	r.t.Helper()
	return r.send(true, contract.Command{Kind: kind, Card: card, ToStage: to, Reason: reason})
}

func (r *rig) itself(kind string, card int64, to string) error {
	r.t.Helper()
	return r.send(false, contract.Command{Kind: kind, Card: card, ToStage: to, Reason: "the next card"})
}

func (r *rig) send(asked bool, cmd contract.Command) error {
	r.t.Helper()
	var by int64
	if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.actors WHERE name='deputy-owner'`).Scan(&by); err != nil {
		r.t.Fatal(err)
	}
	cmd.ID, cmd.By, cmd.Role, cmd.Asked, cmd.Round = fmt.Sprintf("do-%d", time.Now().UnixNano()), contract.ActorID(by), "deputy-owner", asked, -1
	_, err := engine.Apply(r.ctx, r.eng, r.pool, cmd)
	return err
}

// at puts a card at a position on its project's workflow without running anything.
func (r *rig) at(card int64, node, state, stage, blockedIn string) {
	r.t.Helper()
	r.exec(`UPDATE ao.cards c SET workflow_version_id=w.current_version_id, placement_seq=1, engine_node=$2, state=$3, stage_key=$4, blocked_from_stage=NULLIF($5,''), blocked_tag=CASE WHEN $3='blocked' THEN 'OWNER' END,
		due_at=now()+interval '1 day' FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=c.project_id AND c.id=$1`, card, node, state, stage, blockedIn)
}

func refusedWith(t *testing.T, err error, words ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("accepted, want a refusal saying %q", words)
		return
	}
	for _, w := range words {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refused with %q, which does not say %q", err, w)
		}
	}
}

func TestTheDeputyOwnerStartsACardOnlyWhereTheWorkflowTicksIt(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.tick("demo")
	r.tick("second", [2]string{"backlog", "build"})
	no, yes := r.card("demo", "no tick"), r.card("second", "ticked")
	refusedWith(t, r.deputy("move", no, "build", "the owner asked in chat"), "Who may move what", "/moves")
	if v := r.view(no); v.Stage != "backlog" || v.State != "idle" {
		t.Errorf("a refused start changed the card: %+v", v)
	}
	if err := r.deputy("move", yes, "build", "the owner asked in chat"); err != nil {
		t.Fatalf("ticked, refused: %v", err)
	}
	if v := r.view(yes); v.Stage != "build" {
		t.Errorf("the card is not in Build: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND a.name='deputy-owner' AND h.summary LIKE '%the owner asked in chat%'`, yes); n != 1 {
		t.Errorf("%d history rows name the deputy-owner and the reason, want 1", n)
	}
}

func TestTheDeputyOwnerMovesBackBlocksUnblocksAndRerunsWithItsReason(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.tick("demo", [2]string{"build", "backlog"}, [2]string{"build", "blocked"}, [2]string{"blocked", "build"})
	said := func(id int64, reason string) {
		t.Helper()
		if n := r.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND a.name='deputy-owner' AND h.summary LIKE '%'||$2::text||'%'`, id, reason); n != 1 {
			t.Errorf("%d history rows of the deputy-owner say %q, want 1", n, reason)
		}
	}
	c := r.card("demo", "c")
	r.at(c, "n2", "waiting_gate", "build", "")
	refusedWith(t, r.deputy("move", c, "blocked", ""), "reason")
	if err := r.deputy("move", c, "blocked", "waits for the key"); err != nil {
		t.Fatal(err)
	}
	said(c, "waits for the key")
	if err := r.deputy("move", c, "build", "the key is here"); err != nil {
		t.Fatal(err)
	}
	said(c, "the key is here")
	r.at(c, "n2", "blocked", "build", "build")
	refusedWith(t, r.deputy("rerun", c, "", ""), "reason")
	if err := r.deputy("rerun", c, "", "the proxy is up again"); err != nil {
		t.Fatal(err)
	}
	said(c, "the proxy is up again")
	r.at(c, "n2", "waiting_gate", "build", "")
	if err := r.deputy("move", c, "backlog", "not ready to build"); err != nil {
		t.Fatal(err)
	}
	said(c, "not ready to build")
}

func TestTheDeputyOwnerNeverSkipsAGateNorEndsACardWhateverIsTicked(t *testing.T) {
	r := newRig(t, engine.Config{})
	// ticks a saved workflow may not hold (graph validation refuses the gate ones): the engine holds them all the same
	r.tick("demo", [2]string{"backlog", "qa"}, [2]string{"build", "qa"}, [2]string{"build", "done"}, [2]string{"qa", "done"}, [2]string{"blocked", "build"})
	c := r.card("demo", "from the backlog")
	refusedWith(t, r.deputy("move", c, "qa", "skip"), "gate")
	r.exec(`UPDATE ao.cards SET placement_seq=1 WHERE id=$1`, c)
	refusedWith(t, r.deputy("move", c, "qa", "skip"), "gate")
	r.at(c, "n2", "waiting_gate", "build", "")
	refusedWith(t, r.deputy("move", c, "qa", "skip"), "gate")
	refusedWith(t, r.deputy("move", c, "done", "finish"), "only the owner")
	r.at(c, "n5", "waiting_gate", "qa", "")
	refusedWith(t, r.deputy("move", c, "done", "finish"), "only the owner")
	for _, kind := range []string{"approve", "send_back", "decide", "answer", "restore", "cancel"} {
		refusedWith(t, r.deputy(kind, c, "", "x"), "deputy-owner")
	}
	if v := r.view(c); v.Stage != "qa" || v.State != "waiting_gate" {
		t.Errorf("a refused command changed the card: %+v", v)
	}
}

func TestTheDeputyOwnerDoesNotGoPastAQuestionOrARestoreThatWaitsForTheOwner(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.tick("demo", [2]string{"blocked", "build"}, [2]string{"blocked", "backlog"})
	c := r.card("demo", "rounds exceeded")
	r.at(c, "n2", "blocked", "build", "build")
	r.exec(`INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,status,raised_by) SELECT 'q:'||id, project_id, id, 'engine', 'Too many rounds', 'waiting', $2 FROM ao.cards WHERE id=$1`, c, r.user)
	refusedWith(t, r.deputy("rerun", c, "", "go on"), "waits for the owner", "Too many rounds")
	refusedWith(t, r.deputy("move", c, "build", "go on"), "waits for the owner")
	refusedWith(t, r.deputy("move", c, "backlog", "go on"), "waits for the owner")
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND status='waiting'`, c); n != 1 {
		t.Errorf("the owner's question is gone")
	}
	r.exec(`UPDATE ao.decisions SET status='decided', chosen='stop', decided_by=$2, decided_at=now() WHERE card_id=$1`, c, r.user)
	r.exec(`INSERT INTO ao.effects(key,kind,policy,status,card_id) VALUES ('r:1','restore','verify_first','failed',$1)`, c)
	r.exec(`UPDATE ao.cards SET restore_key='r:1' WHERE id=$1`, c)
	refusedWith(t, r.deputy("rerun", c, "", "go on"), "restore")

	// an agent's own question (ask_owner) is the owner's as much as the engine's
	asked := r.card("demo", "the agent asked")
	r.at(asked, "n2", "blocked", "build", "build")
	r.exec(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title) VALUES ('ask:'||$1::bigint,'question',$1,$2,'Which host?')`, asked, r.user)
	refusedWith(t, r.deputy("move", asked, "backlog", "go on"), "waits for the owner", "Which host?")
}

// The system project holds no card at all (the database refuses one), so there is none the deputy-owner could move.
func TestTheSystemProjectHasNoCardToMove(t *testing.T) {
	r := newRig(t, engine.Config{})
	_, err := r.pool.Exec(r.ctx, `INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,1,'x','backlog',$1 FROM ao.projects WHERE kind='system'`, r.user)
	refusedWith(t, err, "takes no cards")
}

// A card blocked while it waits in the Backlog was never placed: it has no workflow version and no step. It goes back to the Backlog, and there is nothing to run again.
func TestACardBlockedInTheBacklogComesBack(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.tick("demo", [2]string{"backlog", "blocked"}, [2]string{"blocked", "backlog"})
	do := func(kind string, card int64, to string) error { return r.deputy(kind, card, to, "waits for the key") }
	owner := func(kind string, card int64, to string) error {
		_, err := r.cmd(contract.Command{Kind: kind, Card: card, ToStage: to, Reason: "waits for the key"})
		return err
	}
	for name, send := range map[string]func(string, int64, string) error{"the deputy-owner": do, "the owner": owner} {
		c := r.card("demo", name)
		if err := do("move", c, "blocked"); err != nil {
			t.Fatalf("%s: block: %v", name, err)
		}
		refusedWith(t, send("rerun", c, ""), "blocked in the Backlog", "Move it back to the Backlog")
		if err := send("move", c, "backlog"); err != nil {
			t.Fatalf("%s: back to the Backlog: %v", name, err)
		}
		if v := r.view(c); v.State != "idle" || v.Stage != "backlog" || v.Tag != "" {
			t.Errorf("%s: %+v", name, v)
		}
		if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, c); n != 0 {
			t.Errorf("%s: %d Inbox items stay open", name, n)
		}
	}
}
