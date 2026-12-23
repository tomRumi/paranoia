package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/store"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callLimit is how long one call to a tool server may take, read per call like the SSH bounds.
func (b *Broker) callLimit(ctx context.Context) (time.Duration, error) {
	if b.CallLimit > 0 {
		return b.CallLimit, nil
	}
	return store.ToolCallLimit(ctx, b.Pool)
}

// send makes one call of a tool on the back end, connecting included, under the call's time limit. A call that failed has no result: status is the row's and words are what the agent is told.
func (g *gateway) send(ctx context.Context, name string, args json.RawMessage) (res *mcp.CallToolResult, status, words string) {
	limit, err := g.lr.b.callLimit(ctx)
	if err != nil {
		return nil, "error", "the tool call time limit (Limits page) could not be read; the call was not made"
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	late := func() bool { return ctx.Err() == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) } // the limit ran out, not the caller going away
	g.mu.Lock()
	cs, err := g.upstream(cctx)
	g.mu.Unlock()
	if err != nil {
		if late() {
			return nil, "error", fmt.Sprintf("the server %s gave no answer within %s while connecting for the tool %s (the tool call time limit, set by the Limits page); the call was not made", g.sg.Name, limit, name)
		}
		return nil, "error", fmt.Sprintf("%s could not be reached; the call was not made", g.sg.Name)
	}
	res, err = cs.CallTool(cctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil && naive.On("retry") { // M2.2 rail: a lost call is repeated
		g.mu.Lock()
		g.dropUpstream()
		cs, _ = g.upstream(ctx)
		g.mu.Unlock()
		res, err = cs.CallTool(cctx, &mcp.CallToolParams{Name: name, Arguments: args})
	}
	switch {
	case err == nil:
		return res, "", ""
	case late():
		// The session is kept: closing it waits for the other calls in flight on it, which would hold this answer and theirs.
		return nil, "unknown", fmt.Sprintf("the tool %s of the server %s gave no answer within %s (the tool call time limit, set by the Limits page): the outcome is UNKNOWN. Do not assume it happened or that it did not; check before you try again.", name, g.sg.Name, limit)
	}
	// The call left. Whether the back end acted is not known, and the broker NEVER repeats a call it lost (design 2.3): the model is told the outcome is unknown.
	g.mu.Lock()
	g.dropUpstream()
	g.mu.Unlock()
	return nil, "unknown", fmt.Sprintf("the connection to %s was lost while %s was running: the outcome is UNKNOWN. Do not assume it happened or that it did not; check before you try again.", g.sg.Name, name)
}
