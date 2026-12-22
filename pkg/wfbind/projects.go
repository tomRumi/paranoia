package wfbind

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
	"agent_orchestrator/pkg/store"
)

// ProjectBinder is the Settings service's side of the binding rules and of the broker (domain/projects BindRepo and Connectors): the rules above, read from the project's rows, and
// the installed connectors with what the project's own offers. Catalog nil: this instance has no broker.
type ProjectBinder struct {
	DB      *pgxpool.Pool
	Catalog Catalog
}

// Unit is the Settings' Postgres unit of work, with these rules.
func (b ProjectBinder) Unit() store.ProjectUnit { return store.ProjectUnit{DB: b.DB, Bind: b.Repo} }

// Repo is the BindRepo over a transaction or the pool.
func (b ProjectBinder) Repo(q store.DBTX) projects.BindRepo { return projBind{q} }

// Installed lists the installed connectors, in the domain's words.
func (b ProjectBinder) Installed(ctx context.Context) ([]integrations.InstalledConnector, error) {
	if b.Catalog == nil {
		return nil, projects.ErrNoBroker
	}
	return Installed(ctx, b.Catalog)
}

// Offer is what the connector the project stores offers (AskInstalled).
func (b ProjectBinder) Offer(ctx context.Context, slug string) projects.Offer {
	o := AskInstalled(ctx, b.DB, b.Catalog, slug)
	return projects.Offer{Verbs: o.Verbs, PublishIsNoop: o.PublishIsNoop, Err: o.Err}
}

type projBind struct{ q Querier }

func (r projBind) Gaps(ctx context.Context, slug string, o projects.Offer) ([]projects.Gap, error) {
	fs, err := Status(ctx, r.q, slug, Offer{Verbs: o.Verbs, PublishIsNoop: o.PublishIsNoop, Err: o.Err})
	if err != nil || len(fs) == 0 {
		return nil, err
	}
	var out []projects.Gap
	for _, g := range GapsOf(slug, fs) { // said as the project page says what is missing: plain words, each with the page that fixes it
		out = append(out, projects.Gap{Text: g.Text, Href: g.Href})
	}
	return out, nil
}
