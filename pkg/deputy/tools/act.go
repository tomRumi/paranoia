package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"agent_orchestrator/pkg/deputy"
)

// act is the write gateway, for the deputy-owner's chat only (the rule of start_check): one of the owner's service actions (pkg/deputy/actions), behind its class's switch, as the deputy-owner. The service writes the history row; a refusal of the
// service or of the switch is the tool's error text. The broker's gateway has already logged the call in ao.tool_calls and served it to a rw run only.
func (s *Server) act(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	if by.Kind != "chat" {
		return "", fmt.Errorf("refused: a check run does not act; act is for chat (a check run browses sites nobody vetted)")
	}
	var in struct {
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("the arguments are not what act takes (action, input): %v", err)
	}
	if s.Actions == nil {
		return "", fmt.Errorf("this server has no gateway onto the owner's services")
	}
	id, err := s.actor(ctx)
	if err != nil {
		return "", err
	}
	return s.Actions.Do(ctx, id, in.Action, in.Input)
}

// listActions is act's catalogue: every action, its input schema, its class and whether the owner has switched the class on.
func (s *Server) listActions(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	if s.Actions == nil {
		return "", fmt.Errorf("this server has no gateway onto the owner's services")
	}
	l, err := s.Actions.List(ctx)
	if err != nil {
		return "", err
	}
	return asJSON(l)
}
