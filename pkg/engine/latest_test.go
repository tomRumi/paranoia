package engine_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// latestRig puts every agent on "Latest Opus" of its own provider, which offers the given Opus models and nothing else of that family.
func latestRig(t *testing.T, script fakes.Behaviour, opus ...string) *rig {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return script }
	for _, q := range []string{
		`UPDATE ao.projects SET wip_limit=10`,
		`UPDATE ao.agent_versions SET model_family='opus'`,
		`UPDATE ao.provider_models SET enabled=false WHERE model LIKE 'claude-opus-%'`,
	} {
		if _, err := r.pool.Exec(r.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range opus {
		r.offer(m)
	}
	return r
}

func (r *rig) offer(model string) {
	if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.provider_models(provider_id,model) SELECT id,$1 FROM ao.providers ON CONFLICT (provider_id,model) DO UPDATE SET enabled=true`, model); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) ran(card int64) (model, answered string) {
	if err := r.pool.QueryRow(r.ctx, `SELECT model, coalesce(resolved_models->>'answered','') FROM ao.runs WHERE card_id=$1 ORDER BY id LIMIT 1`, card).Scan(&model, &answered); err != nil {
		r.t.Fatal(err)
	}
	return model, answered
}

func TestALatestAgentRunsTheNewestModelSwitchedOnWhenTheRunIsCreated(t *testing.T) {
	r := latestRig(t, fakes.Behaviour{After: 100 * time.Millisecond, Result: `{"verdict":"pass"}`, Report: `{"answered_model":"claude-opus-5-6"}`}, "claude-opus-5-5", "claude-opus-5-6")
	versions := r.count(`SELECT count(*) FROM ao.agent_versions`)
	first := r.card("demo", "latest")
	r.move(first, "build")
	r.waitState(first, "waiting_gate", 10*time.Second)
	if m, a := r.ran(first); m != "claude-opus-5-6" || a != "claude-opus-5-6" {
		t.Fatalf("ran %q, answered %q", m, a)
	}
	r.offer("claude-opus-5-10")
	second := r.card("demo", "newer")
	r.move(second, "build")
	r.waitState(second, "waiting_gate", 10*time.Second)
	if m, _ := r.ran(second); m != "claude-opus-5-10" || r.count(`SELECT count(*) FROM ao.agent_versions`) != versions {
		t.Fatalf("after 5-10 was added the next run is %q, with no new agent version", m)
	}
}

func TestALatestAgentWithNoModelOfTheFamilyDoesNotStartAndSaysWhy(t *testing.T) {
	r := latestRig(t, fakes.Behaviour{})
	id := r.card("demo", "none")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "No Opus model is switched on for provider") || r.fl.TotalStarts() != 0 {
		t.Fatalf("%+v, %d starts", v, r.fl.TotalStarts())
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix->>'href' LIKE '/integrations/providers/%/models'`, id); n != 1 {
		t.Fatal("no link to the Models page")
	}
}

func TestAModelTheProviderDoesNotKnowStopsTheCardAtOnce(t *testing.T) {
	r := latestRig(t, fakes.Behaviour{After: 100 * time.Millisecond, Exit: 13, Report: `{"stop_reason":"model_not_found"}`}, "claude-opus-9")
	id := r.card("demo", "wrong")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "does not know the model claude-opus-9") || r.fl.TotalStarts() != 1 {
		t.Fatalf("%+v, %d starts", v, r.fl.TotalStarts())
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix->>'href' LIKE '/integrations/providers/%/models'`, id); n != 1 {
		t.Fatal("no link to the Models page")
	}
}
