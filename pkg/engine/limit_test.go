package engine_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/runlimit"
)

type hideSecret struct{}

func (hideSecret) Redact(_ context.Context, _ string, b []byte) ([]byte, error) {
	return []byte(strings.ReplaceAll(string(b), "s3cret-value", "[redacted]")), nil
}

// PAR-231: an exit 13 at the process limit whose retries are used up stores the limit with its size from the run's environment version and the last call without the run's secret,
// and the block links to the limits.
func TestARunAtItsProcessLimitStoresItAndTheBlockLinksToTheLimits(t *testing.T) {
	r := newRig(t, engine.Config{}, func(d *engine.Deps) { d.Redact, d.Mask = hideSecret{}, func(b []byte) []byte { return b } })
	one, zero := int64(1), int64(0)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 13, Limits: &contract.LimitCounts{PidsMax: &one, OOM: &zero, OOMKill: &zero}, LastCall: `Bash {"command":"skill s3cret-value"}`}
	}
	id := r.card("demo", "forks")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 15*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "retries are used up") {
		t.Fatalf("%+v", v)
	}
	var pids, runs, stored int
	var raw []byte
	if err := r.pool.QueryRow(context.Background(), `SELECT v.pids, r.limit_hit FROM ao.runs r JOIN ao.env_versions v ON v.id=r.env_version_id WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 1`, id).Scan(&pids, &raw); err != nil {
		t.Fatal(err)
	}
	h := runlimit.Parse(raw)
	if h == nil || !h.Pids || h.Memory || h.PidsMax != pids || h.LastCall != `Bash {"command":"skill [redacted]"}` {
		t.Fatalf("stored %s", raw)
	}
	runs, stored = r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id), r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND limit_hit IS NOT NULL`, id)
	if runs < 2 || stored != runs {
		t.Fatalf("%d of %d runs store the limit", stored, runs)
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix->>'href' LIKE '/projects/%/container#env-limits'`, id); n != 1 {
		t.Fatal("the block does not link to the limits")
	}
}
