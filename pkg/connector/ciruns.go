package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Caller asks a project's connector for one verb and returns its answer (broker.AdminClient is one; so is the engine's Connector).
type Caller interface {
	Call(ctx context.Context, project, verb string, in any) ([]byte, error)
}

// ErrNoCIRuns: the project's connector does not offer ci_runs (it has no code profile, or an older one).
var ErrNoCIRuns = errors.New("the project's connector does not offer ci_runs")

// Offers says whether the project's connector offers ci_runs. The manifest needs no secret and no network, so asking costs nothing on the host.
func Offers(ctx context.Context, c Caller, project string) (bool, error) {
	raw, err := c.Call(ctx, project, "manifest", nil)
	if err != nil {
		return false, err
	}
	var m Manifest
	return json.Unmarshal(raw, &m) == nil && m.Offers("ci_runs"), nil
}

// ReadCIRuns is the CI of a project's repository as its code host records it: the one reader of ci_runs. prs false asks for the base branch alone (the connector then does not
// fetch the open requests' runs).
func ReadCIRuns(ctx context.Context, c Caller, project string, prs bool) (*CIRuns, error) {
	raw, err := c.Call(ctx, project, "ci_runs", map[string]any{"prs": prs})
	if err != nil {
		return nil, err
	}
	var r CIRuns
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the CI answer of %s is unreadable: %v", project, err)
	}
	return &r, nil
}
