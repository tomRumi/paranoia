package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/settings"
)

// SettingsUnit is the Postgres settings.UnitOfWork: the SQL of the instance settings pages (design v3 §5).
type SettingsUnit struct {
	DB *pgxpool.Pool
}

// Do runs fn in one transaction and commits it only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (u SettingsUnit) Do(ctx context.Context, fn func(context.Context, settings.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	tx, err := u.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := fn(ctx, settingsRepos{repos{q: tx}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read is the repositories on the pool; their writes fail with integrations.ErrReadOnly.
func (u SettingsUnit) Read() settings.Repos { return settingsRepos{repos{q: u.DB, readOnly: true}} }

type settingsRepos struct{ repos }

func (r settingsRepos) History() integrations.HistoryRepo { return historyRepo(r.repos) }
func (r settingsRepos) Settings() settings.Repo           { return instSettings(r.repos) }
func (r settingsRepos) Users() settings.UserRepo          { return instUsers(r.repos) }
func (r settingsRepos) Projects() settings.ProjectRepo    { return instProjects(r.repos) }
func (r settingsRepos) Providers() settings.ProviderRepo  { return instProviders(r.repos) }

type instProjects repos

func (p instProjects) WithRepo(ctx context.Context) ([]string, error) {
	rows, err := p.q.Query(ctx, `SELECT slug FROM ao.projects WHERE connector IS NOT NULL AND archived_at IS NULL AND kind <> 'system' ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type instSettings repos

func (s instSettings) Lookup(ctx context.Context, name string) ([]byte, bool, error) {
	return settingsRepo{q: s.q}.Lookup(ctx, name)
}

func (s instSettings) Lock(ctx context.Context, name string) ([]byte, bool, error) {
	w, err := repos(s).writer()
	if err != nil {
		return nil, false, err
	}
	var raw []byte
	err = w.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key=$1 FOR UPDATE`, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

func (s instSettings) Put(ctx context.Context, name string, raw []byte, by int64) error {
	w, err := repos(s).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `INSERT INTO ao.settings(key,value,updated_by) VALUES ($1,$2::jsonb,$3) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`, name, string(raw), by)
	return err
}

func (s instSettings) Delete(ctx context.Context, name string) error {
	w, err := repos(s).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `DELETE FROM ao.settings WHERE key=$1`, name)
	return err
}

type instUsers repos

func (u instUsers) NtfyTopic(ctx context.Context, id int64) (string, error) {
	var t string
	err := u.q.QueryRow(ctx, `SELECT coalesce(ntfy_topic,'') FROM ao.users WHERE id=$1`, id).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", contract.Refuse(404, "no such user")
	}
	return t, err
}

func (u instUsers) SetNtfyTopic(ctx context.Context, id int64, topic string) error {
	w, err := repos(u).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `UPDATE ao.users SET ntfy_topic=nullif($2,'') WHERE id=$1`, id, topic)
	return err
}

type instProviders repos

func (p instProviders) BearerKeyed(ctx context.Context) ([]string, error) {
	rows, err := p.q.Query(ctx, `SELECT name FROM ao.providers WHERE removed_at IS NULL AND auth='bearer' AND secret_ref_id IS NOT NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
