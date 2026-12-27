package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/actions"
)

// act reaches the gateway as the deputy-owner's actor, with the action and its input; list_actions lists the actions with their switches; both are tools of the broker's classes.
func TestActAndListActionsGoThroughTheGateway(t *testing.T) {
	var gotBy contract.ActorID
	var gotIn string
	g := &actions.Gateway{
		Actions: []actions.Action{{Name: "limits_set_paused", Class: "limits", Calls: "settings.SetPaused", Target: func(json.RawMessage) (actions.Target, error) {
			return actions.Target{Kind: actions.KindSetting, Name: "paused"}, nil
		},
			Description: "d", Schema: `{"type":"object"}`,
			Run: func(_ context.Context, by contract.ActorID, in json.RawMessage) (actions.Done, error) {
				gotBy, gotIn = by, string(in)
				return actions.Done{Summary: "paused the factory"}, nil
			}}},
		On:     func(_ context.Context, class string) (bool, error) { return class == "limits", nil },
		Policy: func(context.Context, actions.Target) error { return nil },
	}
	s := New(Deps{Who: chatRun, Actions: g, ActorID: func(context.Context) (contract.ActorID, error) { return 42, nil }}, "tok")
	out, err := s.Call(context.Background(), 1, "act", `{"action":"limits_set_paused","input":{"paused":true}}`)
	if err != nil || out != "paused the factory" || gotBy != 42 || gotIn != `{"paused":true}` {
		t.Errorf("out %q err %v by %d in %s", out, err, gotBy, gotIn)
	}
	if _, err := s.Call(context.Background(), 1, "act", `{"action":"deploy"}`); err == nil || !strings.Contains(err.Error(), "no action") {
		t.Errorf("an unknown action: %v", err)
	}
	l, err := s.Call(context.Background(), 1, "list_actions", `{}`)
	if err != nil || !strings.Contains(l, `"action": "limits_set_paused"`) || !strings.Contains(l, `"on": true`) {
		t.Errorf("list: %q %v", l, err)
	}
	if Classes["act"] != "write" || Classes["list_actions"] != "read" {
		t.Errorf("classes: %v %v", Classes["act"], Classes["list_actions"])
	}
	bare := New(Deps{Who: chatRun}, "tok")
	for _, n := range []string{"act", "list_actions"} {
		if _, err := bare.Call(context.Background(), 1, n, `{"action":"x"}`); err == nil || !strings.Contains(err.Error(), "no gateway") {
			t.Errorf("%s without a gateway: %v", n, err)
		}
	}
}

func checkRun(context.Context, int64) (deputy.Caller, error) {
	return deputy.Caller{RunID: 2, Kind: "check"}, nil
}

// A check run browses untrusted sites, so it never acts (the rule of start_check): act is for chat only, and nothing is called. The outer arguments are read strictly: a misspelt
// input key is refused, not read as no input.
func TestActIsForChatOnlyAndReadsItsArgumentsStrictly(t *testing.T) {
	calls := 0
	g := &actions.Gateway{
		Actions: []actions.Action{{Name: "limits_set_paused", Class: "limits", Calls: "settings.SetPaused", Target: func(json.RawMessage) (actions.Target, error) {
			return actions.Target{Kind: actions.KindSetting, Name: "paused"}, nil
		},
			Run: func(context.Context, contract.ActorID, json.RawMessage) (actions.Done, error) {
				calls++
				return actions.Done{Summary: "ok"}, nil
			}}},
		On:     func(context.Context, string) (bool, error) { return true, nil },
		Policy: func(context.Context, actions.Target) error { return nil },
	}
	actor := func(context.Context) (contract.ActorID, error) { return 42, nil }
	byCheck := New(Deps{Who: checkRun, Actions: g, ActorID: actor}, "tok")
	if _, err := byCheck.Call(context.Background(), 2, "act", `{"action":"limits_set_paused","input":{"paused":true}}`); err == nil || !strings.Contains(err.Error(), "refused") || calls != 0 {
		t.Errorf("a check run acted: %v, %d calls", err, calls)
	}
	byChat := New(Deps{Who: chatRun, Actions: g, ActorID: actor}, "tok")
	if _, err := byChat.Call(context.Background(), 1, "act", `{"action":"limits_set_paused","inputs":{"paused":true}}`); err == nil || calls != 0 {
		t.Errorf("a misspelt input key was read as no input: %v, %d calls", err, calls)
	}
	if _, err := byChat.Call(context.Background(), 1, "act", `{"action":"limits_set_paused","input":{"paused":true}}`); err != nil || calls != 1 {
		t.Errorf("chat: %v, %d calls", err, calls)
	}
}

// The policy's name for the deputy-owner's agent is the product's (pkg/deputy cannot be imported by the registry: it reaches pgx).
func TestThePolicyNamesTheDeputysAgent(t *testing.T) {
	if actions.DeputyAgent != deputy.Agent {
		t.Errorf("actions.DeputyAgent %q, deputy.Agent %q", actions.DeputyAgent, deputy.Agent)
	}
}

// The image recipe actions are act calls like every other: a check run, which browses sites nobody vetted, is refused before the gateway is asked.
func TestACheckRunCannotSaveAnImageRecipe(t *testing.T) {
	asked := false
	g := &actions.Gateway{Actions: actions.Registry(actions.Services{}), On: func(context.Context, string) (bool, error) { asked = true; return true, nil }}
	s := New(Deps{Who: checkRun, Actions: g, ActorID: func(context.Context) (contract.ActorID, error) { return 42, nil }}, "tok")
	for _, a := range []string{"environments_get_image", "environments_build_image"} {
		if _, ok := g.ClassOf(a); !ok {
			t.Fatalf("no action %s", a)
		}
		_, err := s.Call(context.Background(), 2, "act", `{"action":"`+a+`","input":{"project":"shop","recipe":{"Base":0}}}`)
		if err == nil || !strings.Contains(err.Error(), "a check run does not act") || asked {
			t.Errorf("%s from a check run: %v, gateway asked %v", a, err, asked)
		}
	}
}
