package wfbind

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	wf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store"
)

// Binder is the designer's side of the binding rules (domain/workflows BindRepo and Asker): the rules above, read from the projects' rows, and the connectors asked what they offer.
// Conn nil: this instance has no broker, so a project that names a connector cannot be checked, and saying so is a finding.
type Binder struct {
	DB   *pgxpool.Pool
	Conn Connector
}

// Unit is the designer's Postgres unit of work, with these rules.
func (b Binder) Unit() store.WorkflowUnit { return store.WorkflowUnit{DB: b.DB, Bind: b.Repo} }

// Repo is the BindRepo over a transaction or the pool.
func (b Binder) Repo(q store.DBTX) wf.BindRepo { return bindRepo{q} }

type bindRepo struct{ q Querier }

func (r bindRepo) Bound(ctx context.Context, wid int64) ([]string, error) {
	ps, err := Bound(ctx, r.q, wid)
	var out []string
	for _, p := range ps {
		out = append(out, p.Slug)
	}
	return out, err
}

func (r bindRepo) Check(ctx context.Context, g *graph.Graph, wid int64, asked map[string]wf.Offer) ([]graph.Finding, []string, error) {
	f, ps, err := Check(ctx, r.q, g, wid, func(p Project) Offer {
		if o, ok := asked[p.Slug]; ok {
			return Offer{Verbs: o.Verbs, PublishIsNoop: o.PublishIsNoop, Err: o.Err}
		}
		return Offer{Err: "the project changed while this was checked; try again"}
	})
	var slugs []string
	for _, p := range ps {
		slugs = append(slugs, p.Slug)
	}
	return f, slugs, err
}

// Ask asks the connector of each project that names one what it offers (design 4.2, 4.6: asked, never guessed).
func (b Binder) Ask(ctx context.Context, slugs []string) map[string]wf.Offer {
	out := map[string]wf.Offer{}
	for _, s := range slugs {
		var conn *string
		if b.DB.QueryRow(ctx, `SELECT connector FROM ao.projects WHERE slug=$1`, s).Scan(&conn) == nil && conn != nil {
			o := AskProject(ctx, b.DB, b.Conn, s)
			out[s] = wf.Offer{Verbs: o.Verbs, PublishIsNoop: o.PublishIsNoop, Err: o.Err}
		}
	}
	return out
}
