package report

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"agent_orchestrator/pkg/graph"
)

// Every figure here was worked out by hand from the rows. Times are minutes from the start of a period of ten hours.
func TestTheFiguresOfFixedRows(t *testing.T) {
	g, err := graph.Parse([]byte(`{"schema":1,"implicit":{"backlog":{"key":"backlog","name":"Backlog"},"blocked":{"key":"blocked","name":"Blocked"}},
		"nodes":[{"id":"n3","type":"agent","x":0,"y":0,"cfg":{"name":"Do"}},{"id":"n4","type":"gate","x":0,"y":0,"cfg":{"name":"Check"}}],"edges":[],"moves":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return from.Add(time.Duration(m) * time.Minute) }
	d := Data{Versions: map[int64]Version{1: {Workflow: 7, Name: "demo: flow", Graph: g}},
		Cards: []Card{{ID: 1, Key: "D-1", State: "running", Version: 1}, {ID: 2, Key: "D-2", State: "done", Version: 1}, {ID: 3, Key: "D-3", State: "idle", Version: 1}}}
	run := func(id, card int64, status string, attempt int, prevFailed bool, created, started, ended int, calls, in, out, cached int64) {
		x := RunRow{ID: id, Card: card, Version: 1, Agent: 5, Node: "n3", Status: status, AgentName: "engineer", Attempt: attempt, PrevFailed: prevFailed,
			Created: at(created), Started: at(started), Calls: calls, In: in, Out: out, Cached: cached}
		x.Ended = at(ended)
		d.Runs = append(d.Runs, x)
	}
	run(1, 1, "ok", 1, false, -30, -30, 60, 9, 900, 90, 0) // created before the period: not one of its runs, its hour inside counts as worked
	run(2, 1, "ok", 1, false, 120, 120, 180, 2, 100, 10, 80)
	run(3, 1, "ok", 1, false, 150, 150, 165, 1, 10, 5, 0) // beside run 2: the same minutes once by step, twice by agent
	run(4, 1, "failed", 1, false, 300, 300, 360, 0, 0, 0, 0)
	run(5, 1, "ok", 2, true, 360, 360, 435, 0, 0, 0, 0) // goes on 15 minutes after the card left its step: not counted at it
	run(6, 2, "ok", 2, false, 190, 0, 0, 0, 0, 0, 0)    // another attempt with no failure before it: not repeated (never started)
	d.Runs[len(d.Runs)-1].Started, d.Runs[len(d.Runs)-1].Ended = time.Time{}, time.Time{}
	hist := func(card int64, m int, action, stage, node, back string) {
		d.History = append(d.History, HistRow{Card: card, At: at(m), Action: action, Stage: stage, Node: node, Back: back, Summary: action + " " + back})
	}
	hist(1, -60, "card.placed", "build", "n3", "")
	hist(1, 240, "card.blocked", "build", "n3", "")
	hist(1, 300, "card.unblocked", "build", "n3", "")
	hist(1, 420, "card.enter", "build", "n4", "")
	hist(1, 480, "gate.sent_back", "build", "n4", "gate")
	hist(1, 480, "card.enter", "build", "n3", "")
	// card 2 has rows from before the history named the step and the cause
	hist(2, 60, "card.placed", "build", "", "")
	hist(2, 120, "connector.sent_back", "build", "", "")
	hist(2, 180, "card.enter", "build", "n3", "")
	hist(2, 240, "card.done", "done", "n8", "")
	// card 3: moved by hand to a step, to Blocked by an old hand move (it stays at its step), to the Backlog, closed and reopened there
	hist(3, 0, "card.moved", "build", "n4", "")
	hist(3, 30, "card.moved", "blocked", "", "")
	hist(3, 60, "card.moved", "backlog", "", "")
	hist(3, 90, "card.closed", "", "", "")
	hist(3, 100, "card.reopened", "", "", "")
	hist(3, 110, "card.routed", "build", "n4", "held")         // a condition the round limit stopped sends nothing back
	hist(3, 115, "connector.sent_back", "build", "n4", "held") // nor does a red CI the limit stopped
	d.Waits = []Wait{{Card: 1, From: at(170), To: at(240)}, {Card: 1, From: at(540)}, {Card: 2, From: at(-500), To: at(-400)}}

	r := Compute(d, from, at(600))

	sum := map[string]time.Duration{}
	for _, s := range r.Slices {
		sum[fmt.Sprintf("%s %s %s", s.CardKey, s.Step.Name, s.What)] += s.Length()
	}
	want := map[string]time.Duration{
		// D-1 was at Do for 0-420 and 480-600: worked 0-60, 120-180, 300-420; answer 180-300 (a question, then Blocked) and 540-600; the rest, a place, is 60-120 and 480-540
		"D-1 Do worked": 4 * time.Hour, "D-1 Do answer": 3 * time.Hour, "D-1 Do rest": 2 * time.Hour,
		"D-1 Check rest": time.Hour,
		"D-2  unknown":   2 * time.Hour, "D-2 Do rest": time.Hour,
		"D-3 Check rest": time.Hour,
	}
	for k, v := range want {
		if sum[k] != v {
			t.Errorf("%s: %v, want %v", k, sum[k], v)
		}
		delete(sum, k)
	}
	for k, v := range sum {
		if v != 0 {
			t.Errorf("%s: %v, want none", k, v)
		}
	}

	var created, failed, repeated, known int
	var calls, in, out, cached int64
	var agent time.Duration
	for _, x := range r.Runs {
		agent += x.Worked()
		if !x.InPeriod {
			continue
		}
		created++
		if x.Failed {
			failed++
		}
		if x.Repeated {
			repeated++
		}
		if x.Known {
			known, calls, in, out, cached = known+1, calls+x.Calls, in+x.In, out+x.Out, cached+x.Cached
		}
	}
	if got := fmt.Sprint(created, failed, repeated, known, calls, in, out, cached); got != "5 1 1 2 3 110 15 80" {
		t.Errorf("runs, failed, repeated, known, calls, in, out, cached: %s", got)
	}
	if agent != 4*time.Hour+30*time.Minute {
		t.Errorf("time worked by agent: %v", agent)
	}
	var back []string
	for _, x := range r.SendBacks {
		back = append(back, x.CardKey+" "+x.Step.Name+" "+x.Kind)
	}
	if want := []string{"D-1 Check gate", "D-2  unknown"}; !slices.Equal(back, want) {
		t.Errorf("send-backs: %q, want %q", back, want)
	}
	if len(r.Workflows) != 1 || !slices.Equal(r.Workflows[0].Steps, []string{"Do", "Check", ""}) {
		t.Errorf("workflows: %+v", r.Workflows)
	}
}
