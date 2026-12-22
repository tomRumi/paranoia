package engine_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/ready"
)

func notReadyRuns(r *rig, id int64) int {
	return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND fail_tag='INFRA' AND started_at IS NULL`, id)
}

// Owner decision 2026-11-21: the not-ready block needs BOTH NotReadyBlockAfter runs in a row AND a streak at least NotReadyBlockSpan old (default 10 min). Four quick runs in a short
// outage do not block the card; they recover by themselves.
func TestFourQuickNotReadyRunsDoNotBlockUnderTheSpan(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "squid_down", "The egress proxy is down. The run is asked again by itself.", "", 0)}
	r := newRig(t, engine.Config{ReadyRetry: 50 * time.Millisecond}, func(d *engine.Deps) { d.Ready = sr }) // the default span: 10 minutes
	id := r.card("demo", "shortout")
	r.move(id, "build")
	deadline := time.Now().Add(20 * time.Second)
	for notReadyRuns(r, id) < engine.NotReadyBlockAfter+1 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if n := notReadyRuns(r, id); n < engine.NotReadyBlockAfter+1 {
		t.Fatalf("only %d not ready runs", n)
	}
	r.staysWaiting(id, 500*time.Millisecond)
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND state='blocked'`, id); n != 0 {
		t.Fatal("a streak of a few seconds blocked the card")
	}
}

// A streak older than the span blocks, with the count in its words.
func TestAStreakOlderThanTheSpanBlocks(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "squid_down", "The egress proxy is down. The run is asked again by itself.", "", 0)}
	r := newRig(t, engine.Config{ReadyRetry: 400 * time.Millisecond, NotReadyBlockSpan: 2 * time.Second}, func(d *engine.Deps) { d.Ready = sr })
	id := r.card("demo", "longout")
	r.move(id, "build")
	start := time.Now()
	v := r.waitState(id, "blocked", 30*time.Second)
	if !strings.Contains(v.Detail, "times in a row") || time.Since(start) < 2*time.Second {
		t.Fatalf("blocked too early or without the count: %v %+v", time.Since(start), v)
	}
}

// One fix link per stop: the block of a streak records the page the finding names, like a configuration block does.
func TestTheNotReadyStreakBlockRecordsItsFix(t *testing.T) {
	rep := ready.Report{}
	rep.Add(ready.Problem{Code: "image_missing", Class: ready.Environment, Text: "The tools image is not built on this machine.", Fix: &ready.Fix{Href: "/health#box-images", Label: "Open Box images"}})
	sr := &scriptedReadiness{rep: rep}
	r := newRig(t, engine.Config{ReadyRetry: 20 * time.Millisecond, NotReadyBlockSpan: time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	id := r.card("demo", "fixlink")
	r.move(id, "build")
	r.waitState(id, "blocked", 20*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix = '{"href": "/health#box-images", "label": "Open Box images"}'::jsonb`, id); n != 1 {
		t.Fatal("the streak block records no fix link")
	}
}
