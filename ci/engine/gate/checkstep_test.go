package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The Checks step (PAR-293), driven through the engine on checks_step.json: the software graph with its code check replaced by a Checks step of k1 (reviewer, must attach a
// diff) and k2 (architect, must attach a report).

type checkWorld struct {
	*World
	card int64
	head string // the commit the launcher gives the next run; "" = none
}

func newCheckWorld(t *testing.T, o Options) *checkWorld {
	t.Helper()
	if o.Graph == "" {
		o.Graph = "checks_step.json"
	}
	w := &checkWorld{World: NewWorld(t, o), head: "commit-1"}
	w.X(`UPDATE ao.projects SET connector='fake' WHERE slug=$1`, Project) // the software graph publishes
	w.FL.HeadOf = func(contract.WakeSpec) string { return w.head }
	w.CheckEvery = true
	w.card = w.NewCard("checked side by side")
	return w
}

// build places the card and finishes the engineer's run.
func (w *checkWorld) build() {
	w.T.Helper()
	if err := w.Move(w.card, "build"); err != nil {
		w.T.Fatal(err)
	}
	w.Settle()
	w.work()
}

// work ends the engineer's live run.
func (w *checkWorld) work() {
	w.T.Helper()
	if w.live("n8") == "" {
		w.T.Fatalf("the engineer does not run: %+v", w.View(w.card))
	}
	w.give("n8", EvDiff)
	w.end("n8", "done", "built")
}

func (w *checkWorld) live(node string) string {
	return w.Str(`SELECT container_name FROM ao.runs WHERE card_id=$1 AND node_id=$2 AND status IN ('starting','running') ORDER BY id DESC LIMIT 1`, w.card, node)
}

func (w *checkWorld) runs(node string) int {
	return w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id=$2`, w.card, node)
}

func (w *checkWorld) see() {
	w.T.Helper()
	for range 4 {
		w.Poll(w.card)
		w.Settle()
	}
}

func (w *checkWorld) end(node, verdict, summary string) {
	w.T.Helper()
	n := w.live(node)
	if n == "" || !w.FL.Finish(n, fakes.Exit{Result: fmt.Sprintf(`{"verdict":%q,"summary":%q}`, verdict, summary)}) {
		w.T.Fatalf("no live run at %s to end: %+v", node, w.View(w.card))
	}
	w.see()
}

// give writes one evidence item as made by the node's latest run.
func (w *checkWorld) give(node, item string) {
	w.T.Helper()
	run := w.Int(`SELECT max(id) FROM ao.runs WHERE card_id=$1 AND node_id=$2`, w.card, node)
	w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,created_by) VALUES ($1,$2,$3,$3,$4)`, w.card, run, item, w.Owner)
	if item == EvDiff {
		w.X(`INSERT INTO ao.evidence(card_id,run_id,kind,title,body,created_by) SELECT $1,$2,'branch_diff','Changed files','diff --git a/x b/x',(SELECT id FROM ao.actors WHERE name='system')
			WHERE NOT EXISTS (SELECT 1 FROM ao.evidence WHERE run_id=$2 AND kind='branch_diff')`, w.card, run)
	}
}

func (w *checkWorld) pass(node string) {
	w.T.Helper()
	w.give(node, map[string]string{"k1": EvDiff, "k2": EvReport}[node])
	w.end(node, "approve", node+" is content")
}

func (w *checkWorld) decisions() []string {
	return w.Strs(`SELECT chosen FROM ao.decisions WHERE card_id=$1 AND gate_node_id='ks' AND status IN ('decided','rejected') ORDER BY id`, w.card)
}

func (w *checkWorld) want(node, state string) View {
	w.T.Helper()
	v := w.View(w.card)
	if v.Node != node || v.State != state {
		w.T.Fatalf("the card is at %q, %s (%s), wanted %q, %s", v.Node, v.State, v.Detail, node, state)
	}
	return v
}

func (w *checkWorld) wantPast() {
	w.T.Helper()
	if v := w.View(w.card); v.Node == "ks" || v.Node == "n8" || !slices.Equal(w.decisions()[len(w.decisions())-1:], []string{"approve"}) {
		w.T.Fatalf("the card did not pass the Checks step: %+v %v", v, w.decisions())
	}
}

func TestChecksRunSideBySideAndSendBackOnce(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	w.want("ks", "running")
	if w.live("k1") == "" || w.live("k2") == "" {
		t.Fatalf("both checks must run: %+v", w.View(w.card))
	}
	if heads := w.Strs(`SELECT DISTINCT head_sha FROM ao.runs WHERE card_id=$1 AND node_id IN ('k1','k2')`, w.card); len(heads) != 1 {
		t.Fatalf("checks on %v", heads)
	}
	w.give("k1", EvDiff)
	w.end("k1", "send_back", "the button does nothing")
	w.want("ks", "running")
	if len(w.decisions()) != 0 {
		t.Fatalf("decided before every check ended: %v", w.decisions())
	}
	w.end("k2", "send_back", "the key is logged")
	w.want("n8", "running")
	if got := w.decisions(); !slices.Equal(got, []string{"send_back"}) {
		t.Fatalf("decisions %v", got)
	}
	reason := w.Str(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='gate.sent_back'`, w.card)
	for _, part := range []string{"the button does nothing", "the key is logged", "Code check", "Security check"} {
		if !strings.Contains(reason, part) {
			t.Errorf("the send-back lacks %q: %s", part, reason)
		}
	}
	handed := w.brief("n8")
	for _, part := range []string{"the button does nothing", "the key is logged"} {
		if !strings.Contains(handed, part) {
			t.Errorf("the engineer's next run is not told %q:\n%s", part, handed)
		}
	}
	// round 2, a new commit: k1 approves without attaching anything, which does not pass on round 1's evidence
	w.head = "commit-2"
	w.work()
	w.pass("k2")
	w.end("k1", "approve", "fine")
	if w.live("k1") == "" {
		t.Fatalf("k1 was not asked for its evidence: %+v", w.View(w.card))
	}
	w.end("k1", "approve", "still fine")
	v := w.want("ks", "blocked")
	if !strings.Contains(v.Detail, "Code check") || strings.Contains(v.Detail, "Security check (architect)") {
		t.Errorf("the block names the wrong checks: %s", v.Detail)
	}
}

// One report sent back holds every check's report whole, however long the others are.
func TestSendBackKeepsEveryLongReport(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	first, second := fullReason("button"), fullReason("key")
	w.end("k1", "send_back", first)
	w.end("k2", "send_back", second)
	w.want("n8", "running")
	reason := w.Str(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='gate.sent_back'`, w.card)
	for _, part := range []string{first, "Security check (architect", second} {
		if !strings.Contains(reason, part) {
			t.Errorf("the send-back lacks %.60q... (%d characters in all)", part, len(reason))
		}
	}
}

func TestChecksWithOneSlotDecideTheSame(t *testing.T) {
	for _, agents := range []int{1, 3} {
		w := newCheckWorld(t, Options{MaxAgents: agents})
		w.build()
		if v := w.View(w.card); agents == 1 && !strings.HasPrefix(v.Detail, "Checks: 1 running, 0 ended, 1 to start") {
			t.Errorf("the status line leaves out the check still to start: %q", v.Detail)
		}
		most := 0
		for _, n := range []string{"k1", "k2"} {
			most = max(most, w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running')`, w.card))
			w.end(n, "send_back", "fault of "+n)
		}
		if most != min(agents, 2) {
			t.Errorf("%d slots: %d checks ran at once", agents, most)
		}
		w.want("n8", "running")
		reason := w.Str(`SELECT summary FROM ao.history WHERE card_id=$1 AND action='gate.sent_back'`, w.card)
		if !slices.Equal(w.decisions(), []string{"send_back"}) || !strings.Contains(reason, "fault of k1") || !strings.Contains(reason, "fault of k2") {
			t.Errorf("%d slots: %v %s", agents, w.decisions(), reason)
		}
		w.Close()
	}
}

func TestChecksPass(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	w.pass("k2")
	w.want("ks", "running")
	w.pass("k1")
	w.wantPast()
}

func TestCheckWithoutResultIsTheOnlyOneRunAgain(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	w.pass("k1")
	w.end("k2", "could_not_finish", "no scanner")
	v := w.want("ks", "blocked")
	if !strings.Contains(v.Detail, "Security check") {
		t.Errorf("the block does not name the check: %s", v.Detail)
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: w.card}); err != nil {
		t.Fatal(err)
	}
	w.see()
	if w.live("k1") != "" || w.runs("k1") != 1 || w.live("k2") == "" {
		t.Fatalf("Re-run must start only the open check: k1 %d runs, %+v", w.runs("k1"), w.View(w.card))
	}
	w.pass("k2")
	w.wantPast()
}

func TestCheckByTheBuilderIsRefused(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	// the reviewer had a run with write access on this card, in an earlier placement
	w.X(`UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer') WHERE card_id=$1 AND node_id='n8'`, w.card)
	if err := w.Move(w.card, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	w.build()
	w.pass("k2")
	v := w.want("ks", "blocked")
	if !strings.Contains(v.Detail, "who built the change cannot check it") {
		t.Errorf("no words: %s", v.Detail)
	}
}

func TestCheckVerdictsAreVoidOnANewCommit(t *testing.T) {
	w := newCheckWorld(t, Options{MaxAgents: 1})
	w.build()
	w.head = "commit-2" // the branch moves while k1 looks: k2 starts on the newer commit
	w.pass("k1")
	if w.live("k2") == "" {
		t.Fatalf("k2 does not run: %+v", w.View(w.card))
	}
	w.pass("k2")
	w.want("ks", "running")
	if w.live("k1") == "" || w.runs("k1") != 2 {
		t.Fatalf("k1 looked at the old commit and must run again: %d runs, %+v", w.runs("k1"), w.View(w.card))
	}
	w.pass("k1")
	w.wantPast()
}

func TestCheckWithoutKnownCommitDoesNotPass(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.FL.HeadOf = func(s contract.WakeSpec) string {
		if s.Agent == "architect" {
			return ""
		}
		return w.head
	}
	w.build()
	w.pass("k1")
	w.pass("k2")
	v := w.want("ks", "blocked")
	if !strings.Contains(v.Detail, "Security check") {
		t.Errorf("the block does not name the check: %s", v.Detail)
	}
}

func TestChecksEscalateOnce(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	w.end("k1", "escalate", "the wording is the owner's call")
	w.end("k2", "escalate", "the licence is unclear")
	w.want("ks", "waiting_gate")
	body := w.Str(`SELECT coalesce(body,'')||' '||coalesce(options::text,'') FROM ao.inbox_items WHERE card_id=$1 AND status='open' ORDER BY id DESC LIMIT 1`, w.card)
	all := body + w.Str(`SELECT string_agg(to_jsonb(d)::text,' ') FROM ao.decisions d WHERE d.card_id=$1`, w.card)
	for _, part := range []string{"the wording is the owner's call", "the licence is unclear"} {
		if !strings.Contains(all, part) {
			t.Errorf("the owner's request lacks %q: %s", part, all)
		}
	}
}

func TestCheckQuestionsStayTheirOwn(t *testing.T) {
	// the deputy-owner may start cards here, so that only the mark refuses its answer
	w := newCheckWorld(t, Options{Graph: variant(t, func(g map[string]any) {
		moves := g["moves"].(map[string]any)
		moves["deputy-owner"] = append(moves["deputy-owner"].([]any), []any{"backlog", "refinement"})
	})})
	w.build()
	ask := func(node string) int64 {
		var id int64
		if err := w.Pool.QueryRow(w.Ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, $3, $3 FROM ao.runs r WHERE r.card_id=$1 AND r.node_id=$2 AND r.status IN ('starting','running') RETURNING id`, w.card, node, "question of "+node).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !w.FL.Finish(w.live(node), fakes.Exit{}) {
			t.Fatal("no run")
		}
		w.see()
		return id
	}
	first := ask("k1")
	if v := w.want("ks", "running"); v.Detail != "Checks: 1 running, 0 ended, 1 waiting for an answer" {
		t.Errorf("the status line leaves a check out: %q", v.Detail)
	}
	second := ask("k2")
	w.want("ks", "waiting_owner")
	status := func(id int64) string { return w.Str(`SELECT status FROM ao.inbox_items WHERE id=$1`, id) }
	w.X(`UPDATE ao.inbox_items SET never_alone='spending' WHERE id=$1`, first)
	w.X(`UPDATE ao.cards SET run_position=1 WHERE id=$1`, w.card) // the owner put the card into an order: the deputy-owner may act on it
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: w.card, Item: second, Option: "yes"}); err != nil {
		t.Fatal(err)
	}
	w.see()
	if status(first) != "open" || w.live("k2") == "" {
		t.Fatalf("after one answer: the other question is %s, %+v", status(first), w.View(w.card))
	}
	w.pass("k2")
	w.want("ks", "waiting_owner")
	if len(w.decisions()) != 0 {
		t.Fatalf("moved on with an open question: %v", w.decisions())
	}
	deputy := Who{Move: "deputy-owner", Actor: int64(w.Int(`SELECT id FROM ao.actors WHERE name='deputy-owner'`))}
	res, err := w.Cmd(deputy, contract.Command{Kind: "answer_for_owner", Card: w.card, Item: first, Option: "no", Source: "the goals say so"})
	if err == nil && !strings.Contains(res.Message, "never-alone") || err != nil && !strings.Contains(err.Error(), "never-alone") || status(first) != "open" {
		t.Fatalf("the deputy-owner answered the marked question: %+v %v, %s", res, err, status(first))
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: w.card, Item: first, Option: "no"}); err != nil {
		t.Fatal(err)
	}
	w.see()
	w.pass("k1")
	w.wantPast()
}

// Only the owner moves a card past a Checks step that has not passed where it is now.
func TestNoHandMovePastAChecksStep(t *testing.T) {
	w := newCheckWorld(t, Options{})
	deputy := Who{Move: "deputy-owner", Actor: int64(w.Int(`SELECT id FROM ao.actors WHERE name='deputy-owner'`))}
	move := func() {
		t.Helper()
		res, err := w.Cmd(deputy, contract.Command{Kind: "move", Card: w.card, ToStage: "qa", Reason: "it is done", Asked: true})
		if err == nil || !strings.Contains(err.Error()+res.Message, `"Checks"`) {
			t.Fatalf("the move past the checks: %+v %v", res, err)
		}
	}
	w.build()
	move()
	w.pass("k1")
	w.pass("k2")
	w.wantPast()
	if err := w.Move(w.card, "build"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	move()
}

// A commit the checks have not seen is not published: the card goes back to the Checks step and says so.
func TestUnseenCommitAfterTheChecks(t *testing.T) {
	w := newCheckWorld(t, Options{})
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	w.build()
	w.pass("k1")
	w.pass("k2")
	w.wantPast()
	for i := 0; i < 6 && w.View(w.card).State != "waiting_gate"; i++ {
		w.FinishGolden(w.card)
		w.Settle()
	}
	w.want("n15", "waiting_gate")
	host.Pushed = "sneaked"
	approve(t, w.World, w.card)
	words := w.Str(`SELECT coalesce(string_agg(summary, ' | '), '') FROM ao.history WHERE card_id=$1 AND action='publish.unseen'`, w.card)
	if w.merged(w.card) || !strings.Contains(words, "a commit nobody saw") || !strings.Contains(words, "The step Checks") {
		t.Fatalf("merged %v: %+v\n%s", w.merged(w.card), w.View(w.card), words)
	}
	if v := w.View(w.card); v.Node != "ks" {
		t.Fatalf("the card is not at the Checks step: %+v", v)
	}
}

// variant is checks_step.json with a change, for the tests that need one more check or a check that may be left out.
func variant(t *testing.T, change func(g map[string]any)) string {
	t.Helper()
	raw, err := os.ReadFile("checks_step.json")
	if err != nil {
		t.Fatal(err)
	}
	var g map[string]any
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	change(g)
	out, _ := json.Marshal(g)
	path := filepath.Join(t.TempDir(), "checks_variant.json")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// brief is what the node's latest run is given to read.
func (w *checkWorld) brief(node string) string {
	w.T.Helper()
	var key, uid string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT r.run_key, c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE c.id=$1 AND r.node_id=$2 ORDER BY r.id DESC LIMIT 1`, w.card, node).Scan(&key, &uid); err != nil {
		w.T.Fatal(err)
	}
	dbtest.RecordPlan(w.T, w.Ctx, w.Pool, key)
	files, err := (&render.Renderer{Pool: w.Pool}).Render(w.Ctx, contract.WakeSpec{RunKey: key, CardUID: uid})
	if err != nil {
		w.T.Fatal(err)
	}
	return string(files["inbox/history.md"]) + string(files["inbox/delta.md"])
}

func TestEveryEscalationIsInTheOneRequest(t *testing.T) {
	w := newCheckWorld(t, Options{Graph: variant(t, func(g map[string]any) {
		g["nodes"] = append(g["nodes"].([]any), map[string]any{"id": "k3", "type": "agent", "x": 400, "y": 720, "cfg": map[string]any{"name": "Phone check", "agent": "tester", "mode": "ro", "retries": 1}})
		g["edges"] = append(g["edges"].([]any), map[string]any{"from": "ks", "to": "k3", "kind": "policy"})
	})})
	w.build()
	w.end("k1", "escalate", "the wording is the owner's call")
	w.end("k2", "escalate", "the licence is unclear")
	w.want("ks", "running")
	w.end("k3", "approve", "fine on a phone")
	w.want("ks", "waiting_gate")
	request := w.Str(`SELECT string_agg(coalesce(title,'')||' '||coalesce(body,'')||' '||coalesce(options::text,''), ' ') FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, w.card) +
		w.Str(`SELECT string_agg(to_jsonb(d)::text, ' ') FROM ao.decisions d WHERE d.card_id=$1 AND d.status='open'`, w.card)
	for _, part := range []string{"Code check", "the wording is the owner's call", "Security check", "the licence is unclear"} {
		if !strings.Contains(request, part) {
			t.Errorf("the owner's request lacks %q: %s", part, request)
		}
	}
}

func TestACheckLeftOutForOneCard(t *testing.T) {
	w := newCheckWorld(t, Options{Graph: variant(t, func(g map[string]any) {
		for _, n := range g["nodes"].([]any) {
			if n := n.(map[string]any); n["id"] == "k2" {
				n["cfg"].(map[string]any)["runs"] = "per_card"
			}
		}
	})})
	key := cardKeyOf(w.World, w.card)
	if err := (&store.Cards{DB: w.Pool}).SetSteps(w.Ctx, key, []string{"k2"}, nil, "no rights change", contract.ActorID(w.Owner)); err != nil {
		t.Fatal(err)
	}
	w.build()
	w.pass("k1")
	w.wantPast()
	if w.runs("k2") != 0 {
		t.Fatalf("the check that was left out ran")
	}
}

// A check starts only when every other container of the card is a live check of the same round.
func TestACheckStartsBesideLiveChecksOfItsRoundOnly(t *testing.T) {
	for _, rmFails := range []bool{false, true} {
		w := newCheckWorld(t, Options{})
		w.build()
		old := []string{w.live("k1")}
		w.end("k1", "send_back", "a fault")
		w.end("k2", "send_back", "another")
		old = append(old, w.live("n8"))
		w.work()
		beside, gone := w.live("k1"), w.live("k2")
		old = append(old, gone)
		planted := false
		w.FL.PrepareHook = func(ctx context.Context, s contract.WakeSpec) error {
			if s.Agent == "architect" && !planted {
				planted = true
				for _, name := range old {
					if !w.FL.Exists(name) {
						if err := w.FL.Start(ctx, contract.WakeSpec{Name: name}); err != nil {
							t.Error(err)
						}
					}
				}
			}
			return nil
		}
		if rmFails {
			w.FL.RemoveHook = func(_ context.Context, name string) error {
				if planted && name == old[1] {
					return errors.New("the removal hangs")
				}
				return nil
			}
		}
		if !w.FL.Kill(gone) {
			t.Fatalf("no run to kill: %+v", w.View(w.card))
		}
		w.see()
		for range 3 {
			w.Advance(time.Hour)
			w.see()
		}
		if !planted {
			t.Fatalf("k2 was not started again: %+v", w.View(w.card))
		}
		if !w.FL.Exists(beside) || w.live("k1") != beside {
			t.Errorf("rm fails %v: the live check beside was stopped or removed", rmFails)
		}
		started := w.live("k2") != "" && w.live("k2") != gone && w.FL.Exists(w.live("k2"))
		if started == rmFails {
			t.Errorf("rm fails %v: k2 started %v: %+v", rmFails, started, w.View(w.card))
		}
		for i, name := range old {
			// a failed removal ends the clearing: what stands after it in the inventory stays too
			if (!rmFails || i == 1) && w.FL.Exists(name) != rmFails {
				t.Errorf("rm fails %v: leftover %d (%s) still there %v", rmFails, i, name, w.FL.Exists(name))
			}
		}
		w.Close()
	}
}
