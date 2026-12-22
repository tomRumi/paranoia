package store

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// targetRepo is ao.project_targets (migration 0740) with the tool server each is reached by.
type targetRepo repos

func (r repos) Targets() integrations.TargetRepo { return targetRepo(r) }

const targetCols = `SELECT t.id, p.slug, t.name, t.may_change, t.tool_server_id FROM ao.project_targets t JOIN ao.projects p ON p.id=t.project_id WHERE t.removed_at IS NULL AND `

func (t targetRepo) read(ctx context.Context, where string, args ...any) ([]integrations.Target, error) {
	rows, err := t.q.Query(ctx, targetCols+where+` ORDER BY p.slug, t.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Target
	var servers []int64
	for rows.Next() {
		var x integrations.Target
		var sid int64
		if err := rows.Scan(&x.ID, &x.Project, &x.Name, &x.MayChange, &sid); err != nil {
			return nil, err
		}
		out, servers = append(out, x), append(servers, sid)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i, sid := range servers {
		ss, err := toolServerRepo(t).list(ctx, ` AND m.id=$1`, sid)
		if err != nil {
			return nil, err
		}
		if len(ss) == 0 { // its server was removed: Remove of a server releases its targets, so only a row written by hand is left
			return nil, contract.Refuse(409, "The target %s of %s names a tool server that is gone.", out[i].Name, out[i].Project)
		}
		out[i].Server = ss[0]
	}
	return out, nil
}

func (t targetRepo) List(ctx context.Context, project string) ([]integrations.Target, error) {
	var id int64
	if err := t.q.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, project).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, contract.Refuse(404, "There is no project %q.", project)
		}
		return nil, err
	}
	return t.read(ctx, `p.id=$1`, id)
}

func (t targetRepo) Get(ctx context.Context, project, name string) (integrations.Target, error) {
	xs, err := t.read(ctx, `p.slug=$1 AND t.name=$2`, project, name)
	if err != nil {
		return integrations.Target{}, err
	}
	if len(xs) == 0 {
		return integrations.Target{}, contract.Refuse(404, "Project %s has no target named %q.", project, name)
	}
	return xs[0], nil
}

func nameTaken(err error, project, name string) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "project_targets_server_live" {
		return contract.Refuse(422, "That tool server is a target of project %s already; one tool server serves one target.", project)
	}
	if errors.As(err, &pe) && pe.Code == "23505" {
		return contract.Refuse(422, "Project %s has a target named %s already; pick another name.", project, name)
	}
	return err
}

func (t targetRepo) Add(ctx context.Context, project, name string, mayChange bool, server int64) (integrations.Target, error) {
	w, err := repos(t).writer()
	if err != nil {
		return integrations.Target{}, err
	}
	var id int64
	err = w.QueryRow(ctx, `INSERT INTO ao.project_targets(project_id, name, may_change, tool_server_id) SELECT p.id,$2,$3,$4 FROM ao.projects p WHERE p.slug=$1 RETURNING id`,
		project, name, mayChange, server).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return integrations.Target{}, contract.Refuse(404, "There is no project %q.", project)
	}
	if err != nil {
		return integrations.Target{}, nameTaken(err, project, name)
	}
	return t.Get(ctx, project, name)
}

func (t targetRepo) Update(ctx context.Context, id int64, name string, mayChange bool) error {
	w, err := repos(t).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.project_targets SET name=$2, may_change=$3 WHERE id=$1 AND removed_at IS NULL`, id, name, mayChange)
	if err != nil {
		return nameTaken(err, "the project", name)
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "That target is gone.")
	}
	return nil
}

func (t targetRepo) Drop(ctx context.Context, id int64) error {
	w, err := repos(t).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `UPDATE ao.project_targets SET removed_at=now() WHERE id=$1 AND removed_at IS NULL`, id)
	return err
}

func (t targetRepo) ProjectLiveRuns(ctx context.Context, project string) ([]integrations.Use, error) {
	rows, err := t.q.Query(ctx, `SELECT r.id, r.run_key FROM ao.runs r JOIN ao.projects p ON p.id=r.project_id WHERE p.slug=$1 AND r.status IN ('starting','running') ORDER BY r.id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Use
	for rows.Next() {
		var id int64
		u := integrations.Use{Kind: integrations.UseLiveRun, Project: project}
		if err := rows.Scan(&id, &u.Name); err != nil {
			return nil, err
		}
		u.Href = "/runs/" + strconv.FormatInt(id, 10)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (t targetRepo) LiveRuns(ctx context.Context, project, name string) ([]integrations.Use, error) {
	rows, err := t.q.Query(ctx, `SELECT r.id, r.run_key FROM ao.runs r JOIN ao.projects p ON p.id=r.project_id WHERE p.slug=$1 AND r.status IN ('starting','running')
		AND r.plan->'targets' @> jsonb_build_array(jsonb_build_object('name',$2::text)) ORDER BY r.id`, project, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Use
	for rows.Next() {
		var id int64
		u := integrations.Use{Kind: integrations.UseLiveRun, Project: project}
		if err := rows.Scan(&id, &u.Name); err != nil {
			return nil, err
		}
		u.Href = "/runs/" + strconv.FormatInt(id, 10)
		out = append(out, u)
	}
	return out, rows.Err()
}

// loadTargets are the project's live targets as Compose reads them (environment.Inputs.Targets), by name; a target whose server is removed is not one.
func loadTargets(ctx context.Context, q Querier, project string) ([]environment.Target, error) {
	rows, err := q.Query(ctx, `SELECT t.name, t.tool_server_id, t.may_change, coalesce(m.url,'') FROM ao.project_targets t JOIN ao.projects p ON p.id=t.project_id
		JOIN ao.mcp_servers m ON m.id=t.tool_server_id WHERE p.slug=$1 AND t.removed_at IS NULL AND m.removed_at IS NULL ORDER BY t.name`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []environment.Target
	for rows.Next() {
		var x environment.Target
		if err := rows.Scan(&x.Name, &x.Server, &x.MayChange, &x.Address); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ProjectTargetsSQL is the live targets of the project aliased p as a JSON list of {name, may_change}: what binding reads (graph.Project.Targets).
const ProjectTargetsSQL = `coalesce((SELECT jsonb_agg(jsonb_build_object('name', t.name, 'may_change', t.may_change) ORDER BY t.name) FROM ao.project_targets t WHERE t.project_id=p.id AND t.removed_at IS NULL), '[]'::jsonb)`
