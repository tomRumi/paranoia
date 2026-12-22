package main

import (
	"context"
	"slices"
	"testing"

	agsvc "agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/pkg/service/agents/memfake"
	"agent_orchestrator/pkg/service/integrations"
)

func moverFixture(t *testing.T, harness, sub string, skills string) (agentMover, *memfake.Store) {
	t.Helper()
	m := memfake.New()
	m.AddProvider("anthropic", "anthropic_oauth", true, "opus", "sonnet")
	m.AddProvider("router", "bearer", true, "gpt")
	m.AddHarness("claude", true, "anthropic_oauth", "anthropic_key")
	m.AddHarness("pi", true, "bearer", "none")
	m.AddAgent("engineer", "anthropic", "opus", "claude", "Build it.")
	svc := &agsvc.Service{UoW: m}
	if _, err := svc.SaveConfig(context.Background(), 7, "engineer", agsvc.Config{Provider: "anthropic", Model: "opus", Effort: "medium", Harness: harness, SubagentModel: sub, Skills: &skills}); err != nil {
		t.Fatal(err)
	}
	return agentMover{svc}, m
}

func last(m *memfake.Store) (provider, model, sub string, skills []string, n int) {
	vs := m.Versions("engineer")
	v := vs[len(vs)-1]
	return v.Provider, v.Model, v.SubagentModel, v.Skills, len(vs)
}

// The mover writes the field that holds what is removed: a model that only the subagent uses moves the subagent model and leaves the agent's own, the agent's own model moves its
// model, a provider moves the agent to the other provider and drops the subagent model of the old one.
func TestTheMoverMovesTheFieldThatHoldsTheModel(t *testing.T) {
	ctx := context.Background()
	mv, m := moverFixture(t, "claude", "sonnet", "")
	if err := mv.MoveModel(ctx, 7, "engineer", integrations.ModelRef{Provider: "anthropic", Model: "sonnet"}, integrations.ModelRef{Provider: "anthropic", Model: "opus"}); err != nil {
		t.Fatal(err)
	}
	if p, model, sub, _, n := last(m); p != "anthropic" || model != "opus" || sub != "opus" || n != 3 {
		t.Fatalf("a model only the subagent used: %s %s sub %q (%d versions)", p, model, sub, n)
	}
	if err := mv.MoveModel(ctx, 7, "engineer", integrations.ModelRef{Provider: "anthropic", Model: "opus"}, integrations.ModelRef{Provider: "anthropic", Model: "sonnet"}); err != nil {
		t.Fatal(err)
	}
	if p, model, sub, _, _ := last(m); p != "anthropic" || model != "sonnet" || sub != "sonnet" { // both held opus: both move
		t.Fatalf("the agent's own model: %s %s sub %q", p, model, sub)
	}
}

// A provider moves the agent to the model picked of another provider, and the subagent model of the old one goes with it.
func TestTheMoverMovesAnAgentOffAProvider(t *testing.T) {
	ctx := context.Background()
	m := memfake.New()
	m.AddProvider("anthropic", "bearer", true, "opus", "sonnet")
	m.AddProvider("router", "bearer", true, "gpt")
	m.AddHarness("pi", true, "bearer", "none")
	m.AddAgent("engineer", "anthropic", "opus", "pi", "Build it.")
	svc := &agsvc.Service{UoW: m}
	mv := agentMover{svc}
	if err := mv.MoveModel(ctx, 7, "engineer", integrations.ModelRef{Provider: "anthropic"}, integrations.ModelRef{Provider: "router", Model: "gpt"}); err != nil {
		t.Fatal(err)
	}
	if p, model, sub, _, n := last(m); p != "router" || model != "gpt" || sub != "" || n != 2 {
		t.Fatalf("off the provider: %s %s sub %q (%d versions)", p, model, sub, n)
	}
}

// DropSkills takes the source's skills out of the agent's list (a bare name is local's) and keeps the rest.
func TestTheMoverDropsTheSkillsOfASource(t *testing.T) {
	ctx := context.Background()
	mv, m := moverFixture(t, "claude", "", "sw-dev team/review other/x")
	if err := mv.DropSkills(ctx, 7, "engineer", "team"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, sk, _ := last(m); !slices.Equal(sk, []string{"sw-dev", "other/x"}) {
		t.Fatalf("skills %v", sk)
	}
	if err := mv.DropSkills(ctx, 7, "engineer", "local"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, sk, _ := last(m); !slices.Equal(sk, []string{"other/x"}) {
		t.Fatalf("skills %v", sk)
	}
}
