package gate

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// PAR-244: a conflict with the base branch uses no review round and has a count of its own; the stop lists every round of the count that ran out.

// event ends the engineer's run and lets the CI step meet "conflict", "red" or "green".
func event(t *testing.T, w *World, host *fakes.CodeHost, id int64, what string) {
	t.Helper()
	host.Conflict, host.CI = nil, "success"
	switch what {
	case "conflict":
		host.Conflict = []string{"a.go"}
	case "red":
		host.CI = "failure"
	}
	implement(t, w, id)
}

func counts(w *World, id int64) map[string]int {
	m := map[string]int{}
	if err := json.Unmarshal([]byte(w.View(id).Rounds), &m); err != nil {
		w.T.Fatal(err)
	}
	return m
}

func question(w *World, id int64) string {
	return w.Str(`SELECT coalesce((SELECT body FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND sub='Continue or stop'), '')`, id)
}

func goOnByOwner(t *testing.T, w *World, id int64) {
	t.Helper()
	item := w.Int(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND sub='Continue or stop'`, id)
	if res, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "decide", Card: id, Item: int64(item), Option: "continue"}); err != nil || !res.Applied {
		t.Fatalf("continue: %+v %v", res, err)
	}
	w.Drain()
}

// requireNewKeys: every visit of the CI step has a key of its own, and no run of the engineer repeats a round number.
func requireNewKeys(t *testing.T, w *World, id int64, visits int) {
	t.Helper()
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE card_id=$1 AND kind='ci_checks'`, id); n != visits {
		t.Fatalf("%d visits of the CI step, %d keys: %v", visits, n, w.Strs(`SELECT key FROM ao.effects WHERE card_id=$1 AND kind='ci_checks'`, id))
	}
	seen := map[string]bool{}
	for _, k := range w.Strs(`SELECT run_key FROM ao.runs WHERE card_id=$1 AND node_id='n8' ORDER BY id`, id) {
		round := k[:strings.LastIndex(k, ":")]
		if seen[round] {
			t.Fatalf("the engineer's round %s was used twice", round)
		}
		seen[round] = true
	}
}

func TestConflictRoundsAreNoReviewRounds(t *testing.T) {
	w, host, id := ciWorld(t, Options{Rounds: 3})
	for i, what := range []string{"conflict", "red", "red", "conflict", "green"} {
		event(t, w, host, id, what)
		if v := w.View(id); v.State != "running" || what != "green" && v.Node != "n8" {
			t.Fatalf("event %d %s: %+v", i, what, v)
		}
		if c := counts(w, id); what != "conflict" && c["@conflict"] != 0 {
			t.Fatalf("event %d %s: the conflict count did not start again: %v", i, what, c)
		}
		requireNewKeys(t, w, id, i+1)
	}
	if v, c := w.View(id), counts(w, id); v.Node != "n10" || c["n22"] != 2 || w.asked(id) != 0 {
		t.Fatalf("at the end: %+v", v)
	}
}

func TestConflictRoundsDoNotHideTheFourthRedCI(t *testing.T) {
	w, host, id := ciWorld(t, Options{Rounds: 3})
	for i, what := range []string{"conflict", "red", "conflict", "red", "conflict", "red", "conflict"} {
		event(t, w, host, id, what)
		if v := w.View(id); v.Node != "n8" || v.State != "running" {
			t.Fatalf("event %d %s: %+v", i, what, v)
		}
	}
	event(t, w, host, id, "red")
	if v := w.View(id); v.State != "blocked" || w.asked(id) != 1 || !strings.Contains(v.Detail, "4 rounds at Wait for CI") {
		t.Fatalf("the fourth red CI: %+v", v)
	}
}

func TestConflictRoundsUnsolvedConflictStops(t *testing.T) {
	for _, limited := range []bool{true, false} {
		t.Run(fmt.Sprintf("limited=%v", limited), func(t *testing.T) {
			w, host, id := ciWorld(t, Options{Rounds: 3})
			if !limited {
				w.X(`UPDATE ao.projects SET review_rounds=NULL`)
			}
			event(t, w, host, id, "red")
			event(t, w, host, id, "green")
			w.WalkTo(id, "n15", "waiting_gate")
			host.Conflict, host.Moved = []string{"a.go"}, "head-after-main-moved"
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
			w.Drain()
			if c := counts(w, id); w.View(id).Node != "n8" || c["@conflict"] != 1 || c["n16"] != 0 {
				t.Fatalf("a conflict at Publish: %+v", w.View(id))
			}
			event(t, w, host, id, "conflict")
			event(t, w, host, id, "conflict")
			if v := w.View(id); v.State != "running" {
				t.Fatalf("after three: %+v", v)
			}
			event(t, w, host, id, "conflict")
			v := w.View(id)
			if !limited {
				if v.State != "running" || w.asked(id) != 0 {
					t.Fatalf("no limit, yet: %+v", v)
				}
				return
			}
			q := question(w, id)
			if v.State != "blocked" || !strings.Contains(v.Detail, "A conflict with the base branch was not solved") || !strings.Contains(q, "Round 4, ") || strings.Contains(q, "CI of") {
				t.Fatalf("the fourth conflict: %+v\n%s", v, q)
			}
			goOnByOwner(t, w, id)
			if v, c := w.View(id), counts(w, id); v.Node != "n8" || v.State != "running" || c["@conflict"] != 1 || c["n22"] != 1 {
				t.Fatalf("after Continue: %+v", v)
			}
		})
	}
}

// Every clean update starts the count again, also one with no commit to judge; a silent host or a diverged branch does not.
func TestConflictRoundsStartAgainOnlyAfterACleanUpdate(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(*fakes.CodeHost)
		count int
	}{
		{"nothing beyond the base", func(h *fakes.CodeHost) { h.NoWork = true }, 0},
		{"silent host", func(h *fakes.CodeHost) { h.Silent = true }, 1},
		{"diverged", func(h *fakes.CodeHost) { h.Diverged = true }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, host, id := ciWorld(t, Options{})
			event(t, w, host, id, "conflict")
			host.Conflict = nil
			c.set(host)
			implement(t, w, id)
			if got := counts(w, id)["@conflict"]; got != c.count {
				t.Fatalf("conflict count %d, want %d: %+v", got, c.count, w.View(id))
			}
		})
	}
}

func TestConflictRoundsTheQuestionListsTheRounds(t *testing.T) {
	w, host, id := ciWorld(t, Options{Rounds: 2})
	red := func(head string) {
		host.Moved = head
		event(t, w, host, id, "red")
	}
	listed := func(q string, want, not []string) {
		t.Helper()
		at := 0
		for i, head := range want {
			line := fmt.Sprintf("- Round %d, ", i+1)
			from := strings.Index(q, line)
			if from < at || !strings.Contains(strings.SplitN(q[max(from, 0):], "\n", 2)[0], "UTC: Wait for CI: the CI of "+head) {
				t.Fatalf("round %d is not %s:\n%s", i+1, head, q)
			}
			at = from
		}
		for _, head := range not {
			if strings.Contains(strings.SplitN(q, "\n\n", 2)[1], head) {
				t.Fatalf("%s is listed:\n%s", head, q)
			}
		}
	}
	red("head-aa")
	event(t, w, host, id, "conflict")
	red("head-bb")
	red("head-cc")
	listed(question(w, id), []string{"head-aa", "head-bb", "head-cc"}, []string{"conflicts with"})
	if d := w.View(id).Detail; strings.Contains(d, "Round 1") {
		t.Fatalf("the Blocked line holds the list: %s", d)
	}
	host.Moved = "head-dd"
	goOnByOwner(t, w, id) // the step looks again: still red
	requireNewKeys(t, w, id, 5)
	red("head-ee")
	red("head-ff")
	listed(question(w, id), []string{"head-dd", "head-ee", "head-ff"}, []string{"head-aa", "head-bb", "head-cc"})
	requireNewKeys(t, w, id, 7)
}

// A send-back at a gate, then Continue there: keys stay new, the refused round is the first of the new list, and rows from before the update are listed too.
func TestConflictRoundsContinueAtAGate(t *testing.T) {
	w, _, id := ciWorld(t, Options{Rounds: 1})
	back := func(reason string) {
		t.Helper()
		w.WalkTo(id, "n15", "waiting_gate")
		v := w.View(id)
		if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: reason}); err != nil {
			t.Fatal(err)
		}
		w.Drain()
	}
	back("first fault")
	back("second\nfault " + strings.Repeat("x", 500))
	q := question(w, id)
	list := q[strings.LastIndex(q, "\n\n")+2:]
	if !strings.Contains(list, "first fault") || !strings.Contains(list, "second fault") || strings.Contains(list, strings.Repeat("x", 301)) {
		t.Fatalf("the list at a gate:\n%s", q)
	}
	goOnByOwner(t, w, id)
	w.X(`ALTER TABLE ao.history DISABLE TRIGGER USER`) // rows as an older version wrote them
	w.X(`UPDATE ao.history SET after=after-'count' WHERE card_id=$1`, id)
	w.X(`ALTER TABLE ao.history ENABLE TRIGGER USER`)
	back("third fault")
	q = question(w, id)
	if !strings.Contains(q, "Round 1, ") || !strings.Contains(q, "second fault") || !strings.Contains(q, "third fault") || strings.Contains(q, "first fault") {
		t.Fatalf("after Continue at a gate:\n%s", q)
	}
	seen := map[string]bool{}
	for _, k := range w.Strs(`SELECT run_key FROM ao.runs WHERE card_id=$1 AND node_id='n8' ORDER BY id`, id) {
		if seen[k[:strings.LastIndex(k, ":")]] {
			t.Fatalf("a round of the engineer was used twice: %s", k)
		}
		seen[k[:strings.LastIndex(k, ":")]] = true
	}
	goOnByOwner(t, w, id)
	w.X(`ALTER TABLE ao.history DISABLE TRIGGER USER`)
	w.X(`UPDATE ao.history SET after=after-'count'-'node' WHERE card_id=$1`, id)
	w.X(`ALTER TABLE ao.history ENABLE TRIGGER USER`)
	back("fourth fault")
	if q = question(w, id); !strings.Contains(q, "1 earlier round could not be listed") || !strings.Contains(q, "Round 2, ") || !strings.Contains(q, "fourth fault") {
		t.Fatalf("a row that names no step:\n%s", q)
	}
}
