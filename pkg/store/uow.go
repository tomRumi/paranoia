package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/domain/integrations"
)

// DBTX is what the repositories run on: a pool or a transaction.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// UnitOfWork is the Postgres integrations.UnitOfWork.
type UnitOfWork struct {
	DB *pgxpool.Pool
}

// Do runs fn in one transaction and commits it only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (u UnitOfWork) Do(ctx context.Context, fn func(context.Context, integrations.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	tx, err := u.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) // a cancelled ctx must not leave the transaction open
	if err := fn(ctx, repos{q: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read is the repositories on the pool; their writes fail with integrations.ErrReadOnly.
func (u UnitOfWork) Read() integrations.Repos { return repos{q: u.DB, readOnly: true} }

type repos struct {
	q        DBTX
	readOnly bool
}

// writer is the one gate of every write: the transaction, or ErrReadOnly for Read's repositories.
func (r repos) writer() (DBTX, error) {
	if r.readOnly {
		return nil, integrations.ErrReadOnly
	}
	return r.q, nil
}

func (r repos) History() integrations.HistoryRepo          { return historyRepo(r) }
func (r repos) Settings() integrations.SettingsRepo        { return settingsRepo{q: r.q} }
func (r repos) Credentials() integrations.CredentialRepo   { return credentialRepo(r) }
func (r repos) Projects() integrations.ProjectsRepo        { return projectRepo(r) }
func (r repos) ToolServers() integrations.ToolServerRepo   { return toolServerRepo(r) }
func (r repos) Providers() integrations.ProviderRepo       { return providerRepo(r) }
func (r repos) SkillSources() integrations.SkillSourceRepo { return skillSourceRepo(r) }
func (r repos) CodeHosts() integrations.CodeHostRepo       { return codeHostRepo(r) }
