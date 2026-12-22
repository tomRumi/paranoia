package ops

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/connector"
)

// CICode is the one way to find the projects whose CI the code host holds and to read it: the ci alert (CICause) and the deputy-owner's get_ci both use it, so they list the same
// projects and ask the same verb.
type CICode struct {
	List func(ctx context.Context) ([]string, error) // the projects that have a connector and are not archived (CodeProjects)
	Call connector.Caller                            // asks a project's connector (the broker)

	mu     sync.Mutex
	offers map[string]offer
}

type offer struct {
	ok bool
	at time.Time
}

// offersFor is how long an answer to "does this connector offer ci_runs" is kept: a connector's verbs change only when it is installed again.
const offersFor = time.Hour

// CodeProjects lists the slugs of the projects that have a connector and are not archived.
func CodeProjects(db *pgxpool.Pool) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		rows, err := db.Query(ctx, `SELECT slug FROM ao.projects WHERE connector IS NOT NULL AND archived_at IS NULL ORDER BY slug`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}
}

// Offers says whether the project's connector offers ci_runs; the answer is kept for offersFor, so the manifest is not asked each round.
func (c *CICode) Offers(ctx context.Context, slug string) (bool, error) {
	c.mu.Lock()
	o, ok := c.offers[slug]
	c.mu.Unlock()
	if ok && time.Since(o.at) < offersFor {
		return o.ok, nil
	}
	yes, err := connector.Offers(ctx, c.Call, slug)
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	if c.offers == nil {
		c.offers = map[string]offer{}
	}
	c.offers[slug] = offer{yes, time.Now()}
	c.mu.Unlock()
	return yes, nil
}

// Projects are the projects of List whose connector offers ci_runs. A project whose manifest cannot be asked is an error, not left out.
func (c *CICode) Projects(ctx context.Context) ([]string, error) {
	all, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range all {
		yes, err := c.Offers(ctx, s)
		if err != nil {
			return nil, err
		}
		if yes {
			out = append(out, s)
		}
	}
	return out, nil
}

// Read is the CI of one project: connector.ErrNoCIRuns when its connector does not offer ci_runs. prs false: the base branch alone.
func (c *CICode) Read(ctx context.Context, slug string, prs bool) (*connector.CIRuns, error) {
	yes, err := c.Offers(ctx, slug)
	if err != nil {
		return nil, err
	}
	if !yes {
		return nil, connector.ErrNoCIRuns
	}
	return connector.ReadCIRuns(ctx, c.Call, slug, prs)
}
