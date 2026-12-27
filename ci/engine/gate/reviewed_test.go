package gate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-174: a code project publishes only what was reviewed and tested. n8 is Implement, n16 Publish, n20 Live check.

func codeCard(t *testing.T, o Options) (*World, *fakes.CodeHost, int64) {
	t.Helper()
	w := NewWorld(t, o)
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	return w, host, atTheGate(t, w, "reviewed only")
}

// sentBack is a card the publish refused: nothing merged, at the code check again, with the reason on its history.
func sentBack(t *testing.T, w *World, id int64) string {
	t.Helper()
	v := w.View(id)
	words := w.Str(`SELECT coalesce(string_agg(summary, ' | '), '') FROM ao.history WHERE card_id=$1 AND action='publish.unseen'`, id)
	if w.merged(id) || v.Stage != "build" || v.Node == "n8" || !strings.Contains(words, "a commit nobody saw") {
		t.Fatalf("merged %v: %+v\n%s", w.merged(id), v, words)
	}
	w.RequireHealthy("after the send-back")
	return v.Node
}

func unseenHead(w *World, id int64) string {
	return w.Str(`SELECT output->>'head' FROM ao.effects WHERE card_id=$1 AND kind='publish' AND output ? 'unseen' ORDER BY started_at DESC LIMIT 1`, id)
}

func TestACommitPushedAfterTheTestIsNotMerged(t *testing.T) {
	dbtest.Parallel(t)
	for name, ci := range map[string]string{"green checks": "success", "running checks": "pending", "red checks": "failure"} {
		t.Run(name, func(t *testing.T) {
			w, host, id := codeCard(t, Options{})
			host.Pushed, host.CI = "sneaked", ci
			approve(t, w, id)
			sentBack(t, w, id)
		})
	}
}

type pushAtMerge struct {
	engine.Connector
	host *fakes.CodeHost
}

func (p pushAtMerge) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	if verb == "merge" && p.host.Pushed == "" {
		p.host.Pushed = "sneaked"
	}
	return p.Connector.Call(ctx, project, verb, in)
}

func TestACommitPushedBetweenTheLookAndTheMergeIsNotMerged(t *testing.T) {
	w, host, id := codeCard(t, Options{})
	w.Conn = pushAtMerge{w.CN, host}
	w.Restart()
	approve(t, w, id)
	if w.merged(id) {
		t.Fatalf("merged: %+v", w.View(id))
	}
	look(w, id)
	sentBack(t, w, id)
}

func TestTheOwnerPublishesWithoutAnotherRound(t *testing.T) {
	w, host, id := codeCard(t, Options{})
	host.Pushed = "sneaked"
	approve(t, w, id)
	sentBack(t, w, id)
	cmd := contract.Command{Kind: "publish_unreviewed", Card: id, Option: unseenHead(w, id), Reason: "a typo fix of my own"}

	if _, err := w.Cmd(w.AsMember(), cmd); err == nil {
		t.Fatal("a member published without another round")
	}
	deputy := w.AsOwner()
	deputy.Move, deputy.Decider = "deputy-owner", false
	if _, err := w.Cmd(deputy, cmd); err == nil {
		t.Fatal("the deputy-owner published without another round")
	}
	bare := cmd
	bare.Reason = " "
	if _, err := w.Cmd(w.AsOwner(), bare); err == nil {
		t.Fatal("published with no reason")
	}
	old := cmd
	old.Option = "another-head"
	if _, err := w.Cmd(w.AsOwner(), old); err == nil {
		t.Fatal("published a head the page did not show")
	}
	w.Drain()
	if w.merged(id) {
		t.Fatal("a refused command merged")
	}

	if _, err := w.Cmd(w.AsOwner(), cmd); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	why := w.Str(`SELECT why FROM ao.decisions WHERE card_id=$1 AND kind='choice' AND chosen='publish' AND decided_by=$2`, id, w.Owner)
	if !w.merged(id) || !strings.Contains(why, "a typo fix of my own") || !strings.Contains(why, "a commit nobody saw") {
		t.Fatalf("merged %v: %+v\n%s", w.merged(id), w.View(id), why)
	}
	w.RequireHealthy("after publishing without another round")
}

func TestTheLiveCheckRunsOnlyWithASite(t *testing.T) {
	dbtest.Parallel(t)
	for name, c := range map[string]struct {
		evidence map[string]string
		runs     bool
	}{
		"a site":              {map[string]string{"kind": "web", "url": "http://site.test"}, true},
		"no site":             {map[string]string{"kind": "files"}, false},
		"web with no address": {map[string]string{"kind": "web"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, id := codeCard(t, Options{})
			b, _ := json.Marshal(c.evidence)
			w.X(`UPDATE ao.projects SET evidence=$1::jsonb WHERE slug=$2`, string(b), Project)
			approve(t, w, id)
			skipped := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='step.skipped'`, id)
			if got := w.runsOf(id, "n20") > 0; !w.merged(id) || got != c.runs || (skipped == 1) == c.runs {
				t.Fatalf("merged %v, live check ran %v, skipped %d: %+v", w.merged(id), got, skipped, w.View(id))
			}
			if v := w.View(id); !c.runs && v.State != "done" {
				t.Fatalf("without a site the card is not done: %+v", v)
			}
		})
	}
}

func history(w *World, id int64, action string) string {
	return w.Str(`SELECT coalesce(string_agg('R-'||coalesce(run_id,0)||' '||summary, E'\n' ORDER BY id), '') FROM ao.history WHERE card_id=$1 AND action=$2`, id, action)
}

func TestTheHistoryNamesTheRealCommitNotTheAgentsWord(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CN.Code = &fakes.CodeHost{CI: "success"}
	id := w.NewCard("the agent reports another commit")
	w.WalkTo(id, "n13", "running")
	w.GiveEvidence(id, EvStep)
	w.GiveEvidence(id, EvReport)
	w.GiveEvidence(id, EvScreenshot)
	w.Finish(id, fakes.Exit{Result: `{"verdict":"pass","summary":"tested commit deadbeefdead","head_sha":"deadbeefdead"}`})
	w.Settle()
	for _, action := range []string{"publish.checked", "publish.tested"} {
		got := history(w, id, action)
		if !strings.Contains(got, "R-") || strings.HasPrefix(got, "R-0 ") || !strings.Contains(got, "head-") || strings.Contains(got, "deadbeef") {
			t.Fatalf("%s: %q", action, got)
		}
	}
}

// mergeAnswer is a host whose merge makes a merge commit of its own; head, when set, is a request merged by hand at that head.
type mergeAnswer struct {
	engine.Connector
	head string
}

func (m mergeAnswer) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	b, err := m.Connector.Call(ctx, project, verb, in)
	var v map[string]any
	if verb != "merge" || err != nil || json.Unmarshal(b, &v) != nil || v["result"] != "merged" {
		return b, err
	}
	v["sha"] = "a-merge-commit"
	if ci, ok := v["ci"].(map[string]any); ok && m.head != "" {
		ci["sha"], v["already"] = m.head, true
	}
	return json.Marshal(v)
}

func TestOnlyAnUnjudgedHeadIsNotedAtAMerge(t *testing.T) {
	dbtest.Parallel(t)
	for name, head := range map[string]string{"a merge commit": "", "merged by hand at another head": "by-hand"} {
		t.Run(name, func(t *testing.T) {
			w, _, id := codeCard(t, Options{})
			w.Conn = mergeAnswer{w.CN, head}
			w.Restart()
			approve(t, w, id)
			got := history(w, id, "publish.unjudged")
			if !w.merged(id) || (got != "") != (head != "") || !strings.Contains(got, head) {
				t.Fatalf("merged %v, noted %q", w.merged(id), got)
			}
		})
	}
}

func TestAPushAfterTheOwnersWordIsSentBack(t *testing.T) {
	w, host, id := codeCard(t, Options{})
	host.Pushed = "sneaked"
	approve(t, w, id)
	sentBack(t, w, id)
	host.CI = "pending"
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "publish_unreviewed", Card: id, Option: unseenHead(w, id), Reason: "mine"}); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	host.Pushed, host.CI = "second push", "success"
	look(w, id)
	look(w, id)
	look(w, id)
	if v := w.View(id); w.merged(id) || v.Node != "n10" {
		t.Fatalf("merged %v: %+v", w.merged(id), v)
	}
	w.RequireHealthy("after the later push")
}

func TestAnUnknownPublishMarkedDoneWithoutASiteStillRunsTheLiveCheck(t *testing.T) {
	w := NewWorld(t, Options{})
	w.X(`UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE slug=$1`, Project)
	id, item := unknownPublish(t, w, "unknown, no site")
	w.CN.Unknown = false
	if err := decide(w, w.AsOwner(), id, item, "mark done"); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "", "done")
	if w.runsOf(id, "n20") != 1 {
		t.Fatalf("live check ran %d times: %+v", w.runsOf(id, "n20"), w.View(id))
	}
}

func TestAnOldPageCannotPublishACardPublishedSince(t *testing.T) {
	w, host, id := codeCard(t, Options{})
	host.Pushed = "sneaked"
	approve(t, w, id)
	sentBack(t, w, id)
	head := unseenHead(w, id)
	w.WalkTo(id, "n15", "waiting_gate")
	approve(t, w, id)
	look(w, id)
	v := w.View(id)
	if !w.merged(id) {
		t.Fatalf("not merged after a full round: %+v", v)
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "publish_unreviewed", Card: id, Option: head, Reason: "from an old page"}); err == nil {
		t.Fatal("accepted after the card was published")
	}
	w.Drain()
	if got := history(w, id, "publish.unreviewed"); got != "" || w.View(id).Node != v.Node {
		t.Fatalf("%q: %+v", got, w.View(id))
	}
}
