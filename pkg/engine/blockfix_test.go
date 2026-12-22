package engine_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
)

// The review of PR #48 (finding 1): a card blocked because a box image is missing said "deploy" and named a script, with no way to it in the GUI. A configuration finding that
// names the page that fixes it (ready.Problem.Fix) Blocks the card INFRA and records that page with the block, so the card links there; the next block of any other kind forgets it.
func TestABlockRecordsThePageThatFixesIt(t *testing.T) {
	var imageMissing ready.Problem // the finding as the launcher records it, read from its JSON (the fix is the field "fix")
	if err := json.Unmarshal([]byte(`{"code":"image_missing","class":"configuration","text":"The image x is not built on this machine. Build it on the Health page, under Box images, then Re-run.",
		"fix":{"href":"/health#box-images","label":"Open Box images"}}`), &imageMissing); err != nil {
		t.Fatal(err)
	}
	sr := &scriptedReadiness{rep: okReport()}
	r := readyRig(t, sr)
	var missing atomic.Bool
	missing.Store(true)
	r.fl.PrepareHook = func(context.Context, contract.WakeSpec) error {
		if missing.Load() {
			return &ready.ProblemError{Problem: imageMissing}
		}
		return nil
	}
	id := r.card("demo", "noimage")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "Health page") {
		t.Fatalf("a missing image Blocks INFRA in words: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix = '{"href": "/health#box-images", "label": "Open Box images"}'::jsonb`, id); n != 1 {
		t.Fatal("the block does not record the page that fixes it")
	}
	missing.Store(false)
	sr.set(problem(ready.Configuration, "secret_missing", "Provider p has no secret set. Give it one in Settings, then Re-run.", "", 0), nil)
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "blocked", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix IS NULL`, id); n != 1 {
		t.Fatal("a block whose finding names no page keeps the page of the block before it")
	}
}
