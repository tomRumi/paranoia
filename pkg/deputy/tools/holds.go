package tools

import (
	"context"
	"encoding/json"
	"strings"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/domain/config"
)

// holds is the one rule for which writes wait for Do it. A run with open egress: every write. A research-marked run (slice 10C, holds by impact): an act of a delegation class that is not
// free after research (config.FreeAfterResearch: backlog triage is), unless the owner allowed that class after research; a switch that cannot be read holds. Its own comments,
// proposals, checks and alert acks are low-impact, reversible and visible, so they stay free; an action that only reads is never held. propose_start is itself a question to the owner:
// it changes nothing until they press Start, so it is never held.
func (s *Server) holds(ctx context.Context, by deputy.Caller, name, args string) bool {
	if Classes[name] != "write" || name == "propose_start" || s.readsOnly(name, args) {
		return false
	}
	if by.OpenEgress {
		return true
	}
	if !by.ResearchMarked || name != "act" || s.Actions == nil {
		return false
	}
	var in struct{ Action string }
	if json.Unmarshal([]byte(args), &in) != nil { // arguments the hold cannot read are held, never passed on for another parser to read its own way
		return true
	}
	class, ok := s.Actions.ClassOf(in.Action)
	if !ok || config.FreeAfterResearch(class) { // an action that is none is refused by the gateway, in words
		return false
	}
	if s.AfterResearch == nil {
		return true
	}
	on, err := s.AfterResearch(ctx, class)
	return err != nil || !on
}

// widens is the second reason an act waits for Do it, in any chat run and whatever the switches say: a workflow change that gives the deputy-owner more than it has (actions Widening).
// The words are what it could do then; "" for every other call.
func (s *Server) widens(ctx context.Context, by deputy.Caller, tool, args string) (string, error) {
	if tool != "act" || by.Kind != "chat" || s.Actions == nil {
		return "", nil
	}
	var in struct {
		Action string
		Input  json.RawMessage
	}
	if json.NewDecoder(strings.NewReader(args)).Decode(&in) != nil { // act refuses what it cannot read
		return "", nil
	}
	return s.Actions.Widening(ctx, in.Action, in.Input)
}

// Changes is what a held workflow save or image recipe would change, in words, for the thread; nil for every other proposal. It is read at each look, so it is compared with the version then in force.
func (s *Server) Changes(ctx context.Context, p deputy.Proposal) []string {
	var in struct {
		Action string
		Input  json.RawMessage
	}
	if p.Source != deputy.SourceDeputy || p.Name != "act" || s.Actions == nil || json.Unmarshal(p.Args, &in) != nil {
		return nil
	}
	lines, err := s.Actions.Changes(ctx, in.Action, in.Input)
	if err != nil {
		return []string{"What this would change could not be worked out; the whole call is below."}
	}
	return lines
}

// readsOnly: the call is act of an action that only reads. act is one tool for every action, so the tool's class alone would hold a list; the action's own Read says it changes nothing.
func (s *Server) readsOnly(tool, args string) bool {
	if tool != "act" || s.Actions == nil {
		return false
	}
	var in struct{ Action string }
	return json.Unmarshal([]byte(args), &in) == nil && s.Actions.Reads(in.Action)
}
