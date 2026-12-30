package store

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
)

// ProjectUnit is the Postgres projects.UnitOfWork: the SQL of a project's Settings (design v3 M5). Bind makes the binding rule's repository over a transaction or the pool (pkg/wfbind
// reads the projects' rows and imports this package, so the composition root passes it in).
type ProjectUnit struct {
	DB   *pgxpool.Pool
	Bind func(DBTX) projects.BindRepo
}

// Do runs fn in one transaction and commits it only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (u ProjectUnit) Do(ctx context.Context, fn func(context.Context, projects.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	tx, err := u.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := fn(ctx, projectRepos{repos: repos{q: tx}, bind: u.Bind}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read is the repositories on the pool; their writes fail with integrations.ErrReadOnly.
func (u ProjectUnit) Read() projects.Repos {
	return projectRepos{repos: repos{q: u.DB, readOnly: true}, bind: u.Bind}
}

type projectRepos struct {
	repos
	bind func(DBTX) projects.BindRepo
}

func (r projectRepos) History() integrations.HistoryRepo { return historyRepo(r.repos) }
func (r projectRepos) Projects() projects.ProjectRepo    { return projSettingsRepo(r.repos) }
func (r projectRepos) Binding() projects.BindRepo        { return r.bind(r.q) }

type projSettingsRepo repos

func (p projSettingsRepo) Get(ctx context.Context, slug string, lock bool) (projects.Project, error) {
	v := projects.Project{Slug: slug}
	sql := `SELECT id, goals, max_agents, review_rounds, wip_limit, active, evidence, connector, connector_config, kind='system', code_host_id IS NOT NULL, shared_places FROM ao.projects WHERE slug=$1 AND archived_at IS NULL`
	if lock && !p.readOnly {
		sql += ` FOR UPDATE`
	}
	err := p.q.QueryRow(ctx, sql, slug).Scan(&v.ID, &v.Goals, &v.MaxAgents, &v.ReviewRounds, &v.WIPLimit, &v.Active, &v.Evidence, &v.Connector, &v.Config, &v.System, &v.OnCodeHost, &v.SharedPlaces)
	if errors.Is(err, pgx.ErrNoRows) || slug == "" {
		return v, contract.Refuse(404, "There is no project %q.", slug)
	}
	return v, err
}

func (p projSettingsRepo) Save(ctx context.Context, v projects.Project, by int64) error {
	w, err := repos(p).writer()
	if err != nil {
		return err
	}
	if _, err := w.Exec(ctx, `SELECT set_config('ao.actor', $1, true)`, strconv.FormatInt(by, 10)); err != nil { // the goals trigger (migration 0010) writes the new version in the name of whoever saved
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.projects SET goals=$2, max_agents=$3, review_rounds=$4, wip_limit=$5, active=(active AND $6), evidence=$7, connector=$8, connector_config=$9, shared_places=$10 WHERE id=$1`,
		v.ID, v.Goals, v.MaxAgents, v.ReviewRounds, v.WIPLimit, v.Active, v.Evidence, v.Connector, v.Config, v.SharedPlaces)
	if err == nil && tag.RowsAffected() == 0 {
		err = contract.Refuse(404, "There is no project %q.", v.Slug)
	}
	return err
}

func (p projSettingsRepo) SwitchOn(ctx context.Context, v projects.Project, by int64, from string) (bool, error) {
	w, err := repos(p).writer()
	if err != nil {
		return false, err
	}
	return SwitchOnTx(ctx, w, v.ID, v.Slug, by, from)
}

func (p projSettingsRepo) GoalsVersions(ctx context.Context, id int64, n int) ([]projects.VersionRow, error) {
	rows, err := p.q.Query(ctx, `SELECT gv.version, a.name, to_char(gv.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'), gv.note FROM ao.goals_versions gv JOIN ao.actors a ON a.id=gv.created_by WHERE gv.project_id=$1 ORDER BY gv.version DESC LIMIT $2`, id, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (v projects.VersionRow, err error) {
		return v, r.Scan(&v.Version, &v.Who, &v.At, &v.Note)
	})
}

func (p projSettingsRepo) SecretRef(ctx context.Context, name string) (projects.SecretRef, bool, error) {
	var v projects.SecretRef
	err := p.q.QueryRow(ctx, `SELECT bao_path, kind FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL AND session_chat IS NULL`, name).Scan(&v.Path, &v.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}
