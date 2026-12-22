package gate

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// M6.2 part 2 (engine half, design 4.6): the restore point is fresh at the publish, the connector's `check` runs before a restore point, a publish whose state is unknown
// and a Live check that failed each ask the owner through an Inbox item with buttons, and there is never a second publish without the owner's "publish again".

func openDecision(w *World, card int64) (item int64, options string) {
	w.T.Helper()
	item = int64(w.Int(`SELECT coalesce((SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open' ORDER BY id DESC LIMIT 1),0)`, card))
	if item != 0 {
		options = w.Str(`SELECT options::text FROM ao.inbox_items WHERE id=$1`, item)
	}
	return
}

func decide(w *World, who Who, card, item int64, option string) error {
	_, err := w.Cmd(who, contract.Command{Kind: "decide", Card: card, Item: item, Option: option})
	return err
}

func pointsTaken(w *World, card int64) int {
	return w.Int(`SELECT count(*) FROM ao.effects WHERE kind='restore_point' AND status='done' AND card_id=$1`, card)
}

// The point taken at the gate is older than restore_point_max_age_minutes when the owner approves: another is taken (no second ask), and it is the publish's newer than the limit.
func TestAStaleRestorePointIsRefreshedBeforeThePublish(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "stale point")
	if n := pointsTaken(w, id); n != 2 {
		t.Fatalf("points before the approval: %d, want 2", n)
	}
	w.Advance(2 * time.Hour)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if n := pointsTaken(w, id); n != 3 {
		t.Fatalf("points after a publish two hours after the last one: %d, want 3 (one refresh)", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.effects p WHERE p.kind='publish' AND p.card_id=$1 AND EXISTS (SELECT 1 FROM ao.effects r WHERE r.kind='restore_point' AND r.status='done' AND r.card_id=p.card_id
		AND r.ended_at <= p.started_at AND r.ended_at > p.started_at - interval '60 minutes')`, id); n != 1 {
		t.Fatalf("the publish has no restore point newer than the limit before it")
	}
	for _, k := range w.Strs(`SELECT key FROM ao.effects WHERE kind='restore_point' AND card_id=$1`, id) {
		if n := w.CN.Taken(k); n != 1 {
			t.Fatalf("point %s was taken %d times", k, n)
		}
	}
	requireOnePublish(t, w, id)
}

// A point younger than the limit is used as it is.
func TestAFreshRestorePointIsNotRefreshed(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "fresh point")
	w.Advance(20 * time.Minute)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if n := pointsTaken(w, id); n != 2 {
		t.Fatalf("points: %d, want 2: a point of 20 minutes is fresh", n)
	}
}

// The connector's `check` runs before a restore point (readiness row connector_check): a connector that says it is not ready stops the work, no point is asked for.
func TestTheConnectorCheckRunsBeforeARestorePoint(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CN.CheckProblems = []string{"the target is not reachable"}
	id := w.NewCard("check fails")
	w.WalkTo(id, "n8", "blocked")
	v := w.View(id)
	if v.State != "blocked" || v.Tag != "INFRA" || !strings.Contains(v.Detail, "not reachable") {
		t.Fatalf("a failed connector check must block the card INFRA with the problem in words: %s", v)
	}
	if w.CN.Calls("check") == 0 || w.CN.Calls("restore_point") != 0 {
		t.Fatalf("check was called %d times, restore_point %d: check must come first and stop the point", w.CN.Calls("check"), w.CN.Calls("restore_point"))
	}
	w.CN.CheckProblems = nil
	if _, err := w.Cmd(w.AsOwner(), cmdRerun(id, "n8")); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	requireOnePublish(t, w, id)
}

// unknownPublish brings a card to a publish whose state the connector cannot tell: Blocked at the connector with the owner's question.
func unknownPublish(t *testing.T, w *World, title string) (int64, int64) {
	id := atTheGate(t, w, title)
	w.CN.Unknown = true
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	// design 4.6: the Live check (ro) runs first and what it saw is attached to the Decision; until it has ended there is no question
	w.WalkTo(id, "n20", "running")
	if item, _ := openDecision(w, id); item != 0 {
		t.Fatalf("the owner was asked before the Live check had looked")
	}
	w.Finish(id, fakes.Exit{Result: `{"verdict":"pass","summary":"the page shows the old text"}`})
	w.Settle()
	item, opts := openDecision(w, id)
	if v := w.View(id); v.State != "blocked" || v.Node != "n16" || item == 0 {
		t.Fatalf("an unknown publish must block the card at the connector with a question in the Inbox: %s item=%d", v, item)
	}
	if opts != `["mark done", "publish again"]` {
		t.Fatalf("the question's buttons are %s, want mark done and publish again", opts)
	}
	if w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting' AND title=$2`, id, "Publish state unknown on "+w.View(id).Key) != 1 {
		t.Fatalf("no waiting engine Decision titled \"Publish state unknown on <card>\"")
	}
	return id, item
}

// "Mark done": the owner says it was published; the engine goes on without publishing anything.
func TestAnUnknownPublishMarkedDoneGoesOnWithoutPublishing(t *testing.T) {
	w := NewWorld(t, Options{})
	id, item := unknownPublish(t, w, "unknown, mark done")
	if err := decide(w, w.AsMember(), id, item, "mark done"); err == nil {
		t.Fatal("a member answered the owner's question")
	}
	if err := decide(w, w.AsOwner(), id, item, "bogus"); err == nil {
		t.Fatal("an option that is not a button was accepted")
	}
	key := publishKey(w, id)
	w.CN.Unknown = false
	if err := decide(w, w.AsOwner(), id, item, "mark done"); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if n := w.CN.Published(key); n != 0 {
		t.Fatalf("publish was called %d times after the owner said it was done", n)
	}
	if got := w.Str(`SELECT status FROM ao.effects WHERE key=$1`, key); got != "done" {
		t.Fatalf("the effect says %q, want done", got)
	}
	if w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND status='waiting'`, id) != 0 {
		t.Fatal("the Decision is still waiting")
	}
	w.RequireHealthy("after mark done")
}

// "Publish again": the owner's click calls publish with a NEW effect key (design 4.6); that is the only second publish there can be.
func TestAnUnknownPublishPublishedAgainUsesANewKeyOnTheOwnersChoice(t *testing.T) {
	w := NewWorld(t, Options{})
	id, item := unknownPublish(t, w, "unknown, publish again")
	old := publishKey(w, id)
	if w.CN.Published(old) != 0 {
		t.Fatal("published before the owner chose")
	}
	w.CN.Unknown = false
	if err := decide(w, w.AsOwner(), id, item, "publish again"); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if w.CN.Published(old) != 0 {
		t.Fatalf("the old key was published")
	}
	keys := w.Strs(`SELECT key FROM ao.effects WHERE kind='publish' AND card_id=$1 AND status='done'`, id)
	if len(keys) != 1 || keys[0] == old || w.CN.Published(keys[0]) != 1 {
		t.Fatalf("done publish keys %v, old %s: want one new key, published once", keys, old)
	}
	if got := w.Str(`SELECT status FROM ao.effects WHERE key=$1`, old); got != "unknown" {
		t.Fatalf("the old effect says %q, want it kept as unknown", got)
	}
	w.RequireHealthy("after publish again")
}

// The connector still cannot say after "publish again": the engine asks again, it does not publish by itself (a second question, a second key).
func TestAnUnknownAnswerAfterPublishAgainAsksAgain(t *testing.T) {
	w := NewWorld(t, Options{})
	id, item := unknownPublish(t, w, "unknown twice")
	if err := decide(w, w.AsOwner(), id, item, "publish again"); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n20", "running") // the connector still cannot say: the Live check looks again before the second question
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.Settle()
	item2, _ := openDecision(w, id)
	if item2 == 0 || item2 == item || w.View(id).State != "blocked" {
		t.Fatalf("a second question was expected, item %d (first %d): %s", item2, item, w.View(id))
	}
	for _, k := range w.Strs(`SELECT key FROM ao.effects WHERE kind='publish' AND card_id=$1`, id) {
		if w.CN.Published(k) != 0 {
			t.Fatalf("key %s was published while the state was unknown", k)
		}
	}
}

// A Live check that fails after the publish blocks the card with the question "restore or keep" (design 4.6, R14).
func liveCheckFailed(t *testing.T, w *World, title string) (int64, int64) {
	id := atTheGate(t, w, title)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n20", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("fail")})
	w.Settle()
	item, opts := openDecision(w, id)
	if v := w.View(id); v.State != "blocked" || v.Node != "n21" || item == 0 {
		t.Fatalf("a failed Live check must block the card with a question: %s item=%d", v, item)
	}
	if opts != `["restore", "keep"]` {
		t.Fatalf("the question's buttons are %s, want restore and keep", opts)
	}
	if w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting' AND title=$2`, id, "Live check failed on "+w.View(id).Key) != 1 {
		t.Fatal("no waiting engine Decision titled \"Live check failed on <card>\"")
	}
	return id, item
}

// The broker refuses a verdict the next condition does not list (pkg/broker/result.go, the verdict vocabulary), so a Live check normally reports "pass" or "fail". This is the BACKSTOP: if a result with another
// word is stored all the same (an older broker, a hand-written row), the engine does not guess a route. The card is Blocked for the owner with "No route", no restore Decision is opened and nothing is restored.
// Next to the "fail" cases above, which route to the restore Decision.
func TestAStoredBugAtTheLiveCheckStillBlocksWithNoRouteAndAsksNothing(t *testing.T) {
	w := NewWorld(t, Options{})
	id := atTheGate(t, w, "live check, bug word")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n20", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("bug")})
	w.Settle()
	v := w.View(id)
	if v.State != "blocked" || !strings.Contains(v.Detail, "No route") || !strings.Contains(v.Detail, "bug") {
		t.Fatalf("a stored bug at the Live check must block the card with \"No route\": %s", v)
	}
	if item, _ := openDecision(w, id); item != 0 {
		t.Fatalf("a result nobody routes opens no question (item %d): the restore Decision is for a failed check", item)
	}
	if n := w.CN.Calls("restore"); n != 0 {
		t.Fatalf("restore was called %d times for a verdict that routes nowhere", n)
	}
	requireOnePublish(t, w, id)
}

func TestAFailedLiveCheckKeptGoesToDone(t *testing.T) {
	w := NewWorld(t, Options{})
	id, item := liveCheckFailed(t, w, "live check, keep")
	if err := decide(w, w.AsMember(), id, item, "keep"); err == nil {
		t.Fatal("a member answered the owner's question")
	}
	if err := decide(w, w.AsOwner(), id, item, "keep"); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if n := w.CN.Calls("restore"); n != 0 {
		t.Fatalf("restore was called %d times when the owner chose to keep", n)
	}
	requireOnePublish(t, w, id)
}

func TestAFailedLiveCheckRestoredCallsRestoreOnceAndStaysBlocked(t *testing.T) {
	w := NewWorld(t, Options{})
	id, item := liveCheckFailed(t, w, "live check, restore")
	if err := decide(w, w.AsOwner(), id, item, "restore"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if n := w.CN.Calls("restore"); n != 1 {
		t.Fatalf("restore was called %d times, want 1", n)
	}
	pt := w.Str(`SELECT output->>'id' FROM ao.effects WHERE kind='restore_point' AND status='done' AND card_id=$1 ORDER BY ended_at DESC, started_at DESC LIMIT 1`, id)
	if w.CN.Restored(pt) != 1 {
		t.Fatalf("the newest point %s was restored %d times", pt, w.CN.Restored(pt))
	}
	if v := w.View(id); v.State != "blocked" || !strings.Contains(v.Detail, "estored") {
		t.Fatalf("after a restore the card stays Blocked and says so: %s", v)
	}
	if w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='restore.done'`, id) != 1 {
		t.Fatal("the restore left no history row")
	}
	w.RequireHealthy("after restore")
}

// The Live check before the question (design 4.6, "unknown ... runs Live check (ro), attaches what it saw"): the run is the graph's own Live check node, read-only, and its words are on the
// Decision and the Inbox item. The publish is not called while it looks, and the question, not a second publish, is what follows.
func TestAnUnknownPublishRunsTheLiveCheckAndAttachesWhatItSaw(t *testing.T) {
	w := NewWorld(t, Options{})
	id, item := unknownPublish(t, w, "unknown, live check first")
	if n := w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n20' AND mode='ro' AND status='ok'`, id); n != 1 {
		t.Fatalf("read-only Live check runs that ended well: %d, want 1", n)
	}
	why := w.Str(`SELECT why FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting'`, id)
	body := w.Str(`SELECT body FROM ao.inbox_items WHERE id=$1`, item)
	for name, txt := range map[string]string{"Decision": why, "Inbox item": body} {
		if !strings.Contains(txt, "the page shows the old text") || !strings.Contains(txt, "Live check") {
			t.Fatalf("the %s does not carry what the Live check saw: %q", name, txt)
		}
	}
	for _, k := range w.Strs(`SELECT key FROM ao.effects WHERE kind='publish' AND card_id=$1`, id) {
		if w.CN.Published(k) != 0 {
			t.Fatalf("key %s was published while the state was unknown", k)
		}
	}
	// Re-run at the connector asks the connector again (it still cannot say): a second look, a second question, still no publish
	if _, err := w.Cmd(w.AsOwner(), cmdRerun(id, "n16")); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n20", "running")
	w.Finish(id, fakes.Exit{Result: `{"verdict":"fail","summary":"404 on the page"}`})
	w.Settle()
	if v := w.View(id); v.State != "blocked" || v.Node != "n16" {
		t.Fatalf("after the second look the card should wait at the connector: %s", v)
	}
	if got := w.Str(`SELECT why FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting' ORDER BY id DESC LIMIT 1`, id); !strings.Contains(got, "404 on the page") {
		t.Fatalf("the second question carries %q, want the second look", got)
	}
	for _, k := range w.Strs(`SELECT key FROM ao.effects WHERE kind='publish' AND card_id=$1`, id) {
		if w.CN.Published(k) != 0 {
			t.Fatalf("key %s was published without the owner's publish again", k)
		}
	}
	w.RequireHealthy("after two looks")
}
