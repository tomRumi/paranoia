package tools

import (
	"context"
	"encoding/json"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/actions"
)

func markedRun(context.Context, int64) (deputy.Caller, error) {
	return deputy.Caller{RunID: 7, Kind: "chat", ResearchMarked: true}, nil
}

// Slice 10C, holds by impact: in a research-marked turn (no open egress) an act of every delegation class but backlog triage is held for Do it, unless the owner allowed that class after
// research (the switch is read at the call; one that cannot be read holds). Its own comments, proposals, checks, alert acks and triage stay free, and so does an action that only reads.
func TestAResearchMarkedTurnHoldsByImpact(t *testing.T) {
	ran := map[string]int{}
	var acts []actions.Action
	for _, c := range []string{"setup", "integrations", "agents", "environments", "schedules", "updates", "workflows", "projects", "limits", "resume", "never_alone", "cards", actions.ClassMoves} {
		c := c
		acts = append(acts, actions.Action{Name: "do_" + c, Class: c, Target: func(json.RawMessage) (actions.Target, error) {
			return actions.Target{Kind: actions.KindSetting, Name: c}, nil
		},
			Run: func(context.Context, contract.ActorID, json.RawMessage) (actions.Done, error) {
				ran[c]++
				return actions.Done{Summary: "did " + c}, nil
			}})
	}
	acts = append(acts, actions.Action{Name: "list_setup", Class: "setup", Read: true, Target: func(json.RawMessage) (actions.Target, error) {
		return actions.Target{Kind: actions.KindSetting, Name: "x"}, nil
	},
		Run: func(context.Context, contract.ActorID, json.RawMessage) (actions.Done, error) {
			ran["read"]++
			return actions.Done{Summary: "listed"}, nil
		}})
	g := &actions.Gateway{Actions: acts, On: func(context.Context, string) (bool, error) { return true, nil }, Policy: func(context.Context, actions.Target) error { return nil }}
	var heldArgs []string
	allowed := map[string]bool{}
	s := New(Deps{Who: markedRun, Actions: g, ActorID: func(context.Context) (contract.ActorID, error) { return 42, nil },
		Hold: func(_ context.Context, _ int64, src, name, _ string, args json.RawMessage) (int64, error) {
			heldArgs = append(heldArgs, string(args))
			return 1, nil
		},
		AfterResearch: func(_ context.Context, class string) (bool, error) { return allowed[class], nil }}, "tok")
	call := func(action string) string {
		t.Helper()
		out, err := s.Call(context.Background(), 7, "act", `{"action":"`+action+`","input":{}}`)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return out
	}
	for _, c := range []string{"setup", "integrations", "agents", "environments", "schedules", "updates", "workflows", "projects", "limits", "resume", "never_alone", actions.ClassMoves} { // a card move waits too
		if out := call("do_" + c); out != deputy.HeldWords || ran[c] != 0 {
			t.Errorf("class %s in a marked turn: %q (ran %d)", c, out, ran[c])
		}
	}
	if out := call("do_cards"); out != "did cards" {
		t.Errorf("backlog triage is free after research: %q", out)
	}
	if out := call("list_setup"); out != "listed" {
		t.Errorf("a read action is free: %q", out)
	}
	if len(heldArgs) != 12 {
		t.Errorf("held %d, want 12", len(heldArgs))
	}
	allowed["setup"] = true
	if out := call("do_setup"); out != "did setup" || ran["setup"] != 1 {
		t.Errorf("setup allowed after research: %q", out)
	}
	// the free writes of its own server: none is held (past the hold they fail, or panic, for want of a database here, which is not a hold)
	tryCall := func(name, args string) (out string) {
		defer func() { recover() }()
		out, _ = s.Call(context.Background(), 7, name, args)
		return out
	}
	for name, args := range map[string]string{"comment_on_card": `{"card":"X-1","text":"hi"}`, "file_proposal": `{"project":"p","title":"t","evidence":"e","change":"c"}`,
		"record_check": `{"card":"X-1","verdict":"fail","summary":"s"}`, "start_check": `{"card":"X-1"}`, "ack_alert": `{"id":3}`} {
		if out := tryCall(name, args); out == deputy.HeldWords {
			t.Errorf("%s was held in a marked turn", name)
		}
	}
	if len(heldArgs) != 12 {
		t.Errorf("a free write was held: %d", len(heldArgs))
	}
	// no way to read the switch: held, never done
	s.AfterResearch = nil
	if out := call("do_setup"); out != deputy.HeldWords || ran["setup"] != 1 {
		t.Errorf("an unreadable switch let setup through: %q", out)
	}
	// arguments the hold cannot parse: held, never passed on for the gateway to read its own way
	s.AfterResearch = func(_ context.Context, class string) (bool, error) { return allowed[class], nil }
	for _, args := range []string{`{"action":"do_setup","input":{}`, `{"action":["do_setup"]}`, `not json`} {
		if out := tryCall("act", args); out != deputy.HeldWords || ran["setup"] != 1 {
			t.Errorf("act with arguments that do not parse, %s, in a marked turn: %q", args, out)
		}
	}
}
