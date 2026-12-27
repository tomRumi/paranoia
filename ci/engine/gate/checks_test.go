package gate

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-57: CI runs after the step that writes (node n22 of the software workflow), before anybody is asked to look. n8 Implement, n10 the first reviewer, n16 Publish.

func ciWorld(t *testing.T, o Options) (*World, *fakes.CodeHost, int64) {
	t.Helper()
	w := NewWorld(t, o)
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	id := w.NewCard("ci card")
	w.WalkTo(id, "n8", "running")
	return w, host, id
}

// look is the recheck of a waiting card, or the webhook's wake.
func look(w *World, id int64) {
	w.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1 AND state='ready'`, id)
	w.Drain()
}

func cardKeyOf(w *World, id int64) string { return w.View(id).Key }

func implement(t *testing.T, w *World, id int64) {
	t.Helper()
	if !w.FinishGolden(id) {
		t.Fatalf("no run to finish: %+v", w.View(id))
	}
	w.Drain() // not Settle: a waiting card looks again every 15 s for as long as it waits
}

func (w *World) asked(id int64) int {
	return w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind<>'notice' AND status='open'`, id)
}

func (w *World) runsOf(id int64, node string) int {
	return w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id=$2`, id, node)
}

func TestARedCIGoesBackToTheSameEngineerWithTheReason(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	var mu sync.Mutex
	var verbs []string
	w.FL.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		verbs = append(verbs, s.Verb)
		mu.Unlock()
		return fakes.Hold
	}
	var log strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&log, "line %d end\n", i)
	}
	host.CI, host.Log = "failure", log.String()
	implement(t, w, id)
	v := w.View(id)
	if v.Node != "n8" || v.State != "running" || w.runsOf(id, "n10") != 0 || w.asked(id) != 0 {
		t.Fatalf("after a red CI: %+v, reviewer runs %d, owner asked %d", v, w.runsOf(id, "n10"), w.asked(id))
	}
	mu.Lock()
	if len(verbs) != 1 || verbs[0] != "deliver" {
		t.Fatalf("the engineer was not woken in the same session: %v", verbs)
	}
	mu.Unlock()
	body := w.Str(`SELECT body FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title LIKE 'CI failure for %'`, id)
	for _, want := range []string{"Commit: head-", "Failing check: ci.yml / quick", "Link: http://fake/runs/" + cardKeyOf(w, id), "line 300 end", "line 201 end"} {
		if !strings.Contains(body, want) {
			t.Errorf("the ci_run evidence lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "line 200 end") {
		t.Errorf("the log was not cut to its last 100 lines")
	}
	host.CI = "success"
	implement(t, w, id)
	if v := w.View(id); v.Node != "n10" || v.State != "running" {
		t.Fatalf("after a green CI: %+v", v)
	}
	w.RequireHealthy("after a red and a green CI")
}

func TestNobodyIsAskedUntilTheCIOfTheHeadIsGreen(t *testing.T) {
	dbtest.Parallel(t)
	for _, c := range []struct {
		name string
		set  func(*fakes.CodeHost)
		on   bool
	}{
		{"pending", func(h *fakes.CodeHost) { h.CI = "pending" }, false},
		{"an older commit's green", func(h *fakes.CodeHost) { h.Stale = "an-older-commit" }, false},
		{"green", func(*fakes.CodeHost) {}, true},
		{"no CI", func(h *fakes.CodeHost) { h.CI = "none" }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, host, id := ciWorld(t, Options{})
			c.set(host)
			implement(t, w, id)
			v := w.View(id)
			if c.on {
				if v.Node != "n10" || v.State != "running" {
					t.Fatalf("the card did not go on: %+v", v)
				}
				return
			}
			for range 3 {
				look(w, id)
			}
			v = w.View(id)
			if v.Node != "n22" || v.State != "ready" || !strings.Contains(v.Detail, "Waiting for the checks of") || w.RunOf(id) != "" || w.asked(id) != 0 {
				t.Fatalf("the card did not wait: %+v, run %q, owner asked %d", v, w.RunOf(id), w.asked(id))
			}
			host.CI, host.Stale = "success", ""
			look(w, id)
			if v := w.View(id); v.Node != "n10" {
				t.Fatalf("after the green: %+v", v)
			}
		})
	}
}

func TestEveryRedCIIsARoundAndTheLimitAsksTheOwner(t *testing.T) {
	dbtest.Parallel(t)
	for _, limited := range []bool{true, false} {
		t.Run(fmt.Sprintf("limited=%v", limited), func(t *testing.T) {
			w, host, id := ciWorld(t, Options{Rounds: 2})
			if !limited {
				w.X(`UPDATE ao.projects SET review_rounds=NULL`)
			}
			host.CI = "failure"
			for i := 1; i <= 2; i++ {
				implement(t, w, id)
				if v := w.View(id); v.Node != "n8" || v.State != "running" || !strings.Contains(v.Rounds, fmt.Sprintf(`"n22": %d`, i)) {
					t.Fatalf("red CI %d: %+v", i, v)
				}
			}
			implement(t, w, id)
			asked := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND sub='Continue or stop'`, id)
			if v := w.View(id); limited && (asked != 1 || v.State == "running") || !limited && (asked != 0 || v.State != "running" || v.Node != "n8") {
				t.Fatalf("the third red CI: %+v, asked %d", v, asked)
			}
		})
	}
}

func TestACancelledCIOrASilentHostCostsNothing(t *testing.T) {
	dbtest.Parallel(t)
	for _, c := range []struct {
		name    string
		set     func(*fakes.CodeHost)
		words   string
		notices int
	}{
		{"cancelled", func(h *fakes.CodeHost) { h.CI = "cancelled" }, "was cancelled or skipped", 1},
		{"silent host", func(h *fakes.CodeHost) { h.Silent = true }, "did not answer", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, host, id := ciWorld(t, Options{})
			c.set(host)
			implement(t, w, id)
			for range 6 {
				look(w, id)
			}
			v := w.View(id)
			notices := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='notice' AND status='open'`, id)
			if v.Node != "n22" || v.State != "ready" || v.Attempts != 0 || v.Rounds != "{}" || w.RunOf(id) != "" || !strings.Contains(v.Detail, c.words) || notices != c.notices {
				t.Fatalf("while waiting: %+v, run %q, notices %d", v, w.RunOf(id), notices)
			}
			host.CI, host.Silent = "success", false
			look(w, id)
			if v := w.View(id); v.Node != "n10" || v.Rounds != "{}" {
				t.Fatalf("after the green: %+v", v)
			}
			if n := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='notice' AND status='open'`, id); n != 0 {
				t.Fatalf("the notice stayed open")
			}
		})
	}
}

func TestAConflictAtTheChecksStepWakesTheEngineerWithTheFiles(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	host.Conflict = []string{"a.go", "docs/b.md"}
	implement(t, w, id)
	body := w.Str(`SELECT body FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title LIKE 'Conflict with main: %'`, id)
	if v := w.View(id); v.Node != "n8" || v.State != "running" || !strings.Contains(v.Rounds, `"@conflict": 1`) || !strings.Contains(body, "a.go\ndocs/b.md") || w.CN.Calls("mr_open") != 0 {
		t.Fatalf("a conflict: %+v\n%s", v, body)
	}
}

func TestADivergedBranchBlocks(t *testing.T) {
	w, host, id := ciWorld(t, Options{})
	host.Diverged = true
	implement(t, w, id)
	if v := w.View(id); v.State != "blocked" || !strings.Contains(v.Detail, "both moved on") {
		t.Fatalf("a diverged branch: %+v", v)
	}
}

// At Publish a branch that main moved past is brought up to date and waits for its CI, then merges with no second approval; a conflict or a red goes back to the engineer.
func TestPublishBringsTheBranchUpToDateFirst(t *testing.T) {
	dbtest.Parallel(t)
	for _, what := range []string{"clean", "conflict", "red"} {
		t.Run(what, func(t *testing.T) {
			w, host, id := ciWorld(t, Options{})
			w.WalkTo(id, "n15", "waiting_gate")
			before := w.CN.Updates()
			host.Moved, host.CI = "head-after-main-moved", "pending"
			if what == "conflict" {
				host.Conflict = []string{"a.go"}
			}
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
			w.Drain()
			key := cardKeyOf(w, id)
			if what == "conflict" {
				if v := w.View(id); v.Node != "n8" || v.State != "running" || !strings.Contains(v.Rounds, `"@conflict": 1`) || w.CN.Merged(key) {
					t.Fatalf("a conflict at Publish: %+v", v)
				}
				return
			}
			if v := w.View(id); w.CN.Updates() <= before || w.CN.Merged(key) || v.State != "ready" || !strings.Contains(v.Detail, "Waiting for the checks of") {
				t.Fatalf("a branch behind main at Publish: %+v, updates %d -> %d", v, before, w.CN.Updates())
			}
			if what == "red" {
				host.CI = "failure"
				look(w, id)
				if v := w.View(id); v.Node != "n8" || v.State != "running" || !strings.Contains(v.Rounds, `"n16": 1`) || w.CN.Merged(key) {
					t.Fatalf("a red CI at Publish: %+v", v)
				}
				return
			}
			host.CI = "success"
			look(w, id)
			if !w.CN.Merged(key) || w.asked(id) != 0 {
				t.Fatalf("after the green: merged %v, asked %d, %+v", w.CN.Merged(key), w.asked(id), w.View(id))
			}
		})
	}
}

// Going on because the code host has no check for the commit is said on the card's history, once for that commit, and the next agent reads it there, not as a red CI. A
// green one and a project without a code host say nothing.
func TestGoingOnWithoutAnyCIIsSaidOnce(t *testing.T) {
	dbtest.Parallel(t)
	const said = `SELECT coalesce(string_agg(summary, '|'),'') FROM ao.history WHERE card_id=$1 AND action='connector.nochecks'`
	for _, c := range []string{"no CI", "green", "no code host"} {
		t.Run(c, func(t *testing.T) {
			w, host, id := ciWorld(t, Options{})
			switch c {
			case "no CI":
				host.CI = "none"
			case "no code host":
				w.CN.Code = nil
			}
			implement(t, w, id)
			if v := w.View(id); v.Node != "n10" {
				t.Fatalf("the card did not go on: %+v", v)
			}
			got := w.Str(said, id)
			if c != "no CI" {
				if got != "" {
					t.Fatalf("history: %q", got)
				}
				return
			}
			head := "head-"
			if !strings.HasPrefix(got, "No checks ran for "+head) || !strings.HasSuffix(got, ": the repository has no CI for it and the base branch requires none") || strings.Contains(got, "|") {
				t.Fatalf("history: %q", got)
			}
			var key, uid string
			if err := w.Pool.QueryRow(w.Ctx, `SELECT r.run_key, c.uid::text FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE c.id=$1 ORDER BY r.id DESC LIMIT 1`, id).Scan(&key, &uid); err != nil {
				t.Fatal(err)
			}
			dbtest.RecordPlan(t, w.Ctx, w.Pool, key)
			files, err := (&render.Renderer{Pool: w.Pool}).Render(w.Ctx, contract.WakeSpec{RunKey: key, CardUID: uid})
			if err != nil {
				t.Fatal(err)
			}
			var all strings.Builder
			for _, b := range files {
				all.Write(b)
			}
			if text := all.String(); !strings.Contains(text, got) || strings.Contains(text, "CI failure") || strings.Contains(text, "sent your work back") {
				t.Errorf("the next agent's run text:\n%s", text)
			}
			// the same commit comes by again
			for _, it := range evidenceAfter["n10"] {
				w.GiveEvidence(id, it)
			}
			w.Finish(id, fakes.Exit{Result: PassResult("send_back")})
			w.Drain()
			implement(t, w, id)
			if v := w.View(id); v.Node != "n10" || w.Int(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND node_id='n10'`, id) != 2 {
				t.Fatalf("the second time round: %+v", v)
			}
			if again := w.Str(said, id); again != got {
				t.Fatalf("said twice for one commit: %q", again)
			}
		})
	}
}
