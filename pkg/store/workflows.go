package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/domain/integrations"
	wf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
)

// WorkflowUnit is the Postgres workflows.UnitOfWork: the SQL of the workflow designer (design v3 M5). Bind makes the binding rules' repository over a transaction or the pool (pkg/wfbind
// reads the projects' rows and imports this package, so the composition root passes it in).
type WorkflowUnit struct {
	DB   *pgxpool.Pool
	Bind func(DBTX) wf.BindRepo
}

// Do runs fn in one transaction and commits it only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (u WorkflowUnit) Do(ctx context.Context, fn func(context.Context, wf.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	tx, err := u.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := fn(ctx, workflowRepos{repos: repos{q: tx}, bind: u.Bind}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read is the repositories on the pool; their writes fail with integrations.ErrReadOnly.
func (u WorkflowUnit) Read() wf.Repos {
	return workflowRepos{repos: repos{q: u.DB, readOnly: true}, bind: u.Bind}
}

type workflowRepos struct {
	repos
	bind func(DBTX) wf.BindRepo
}

func (r workflowRepos) History() integrations.HistoryRepo { return historyRepo(r.repos) }
func (r workflowRepos) Workflows() wf.WorkflowRepo        { return workflowRepo(r.repos) }
func (r workflowRepos) Binding() wf.BindRepo              { return r.bind(r.q) }

type workflowRepo repos

// bySeed is the seed's own mark on a version, the one pkg/seed reads: written by the system actor with the note 'seed'.
const bySeed = `(%[1]s.note='seed' AND %[1]s.created_by=(SELECT id FROM ao.actors WHERE name='system'))`

func (x workflowRepo) Current(ctx context.Context, slug string, lock bool) (wf.Workflow, error) {
	sql := `SELECT w.id, w.slug, w.name, coalesce(v.id,0), coalesce(v.version,0), coalesce(v.note,''), coalesce(v.graph::text,''),
		v.id IS NOT NULL AND NOT ` + fmt.Sprintf(bySeed, "v") + ` AND EXISTS (SELECT 1 FROM ao.workflow_versions s WHERE s.workflow_id=w.id AND ` + fmt.Sprintf(bySeed, "s") + `),
		w.kind, coalesce(p.slug,''), coalesce(f.id,0), coalesce(t.slug,''), coalesce(f.version,0), coalesce(t.current_version_id,0), coalesce((SELECT version FROM ao.workflow_versions WHERE id=t.current_version_id),0)
		FROM ao.workflows w LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id LEFT JOIN ao.projects p ON p.id=w.project_id
		LEFT JOIN ao.workflow_versions f ON f.id=(SELECT template_version_id FROM ao.workflow_versions s WHERE s.workflow_id=w.id AND s.template_version_id IS NOT NULL ORDER BY s.version DESC LIMIT 1)
		LEFT JOIN ao.workflows t ON t.id=f.workflow_id WHERE w.slug=$1`
	if lock && !x.readOnly {
		sql += ` FOR UPDATE OF w`
	}
	var o wf.Workflow
	var raw string
	if err := x.q.QueryRow(ctx, sql, slug).Scan(&o.ID, &o.Slug, &o.Name, &o.VersionID, &o.Version, &o.Note, &raw, &o.Designer,
		&o.Kind, &o.Owner, &o.FromID, &o.FromSlug, &o.FromVersion, &o.TplCurrentID, &o.TplCurrent); errors.Is(err, pgx.ErrNoRows) {
		return o, wf.ErrNoWorkflow
	} else if err != nil {
		return o, err
	}
	if raw != "" {
		g, err := graph.Parse([]byte(raw))
		if err != nil {
			return o, fmt.Errorf("version %d of %s does not parse: %w", o.Version, slug, err)
		}
		o.G = g
	}
	return o, nil
}

func (x workflowRepo) Create(ctx context.Context, slug, name string) (int64, bool, error) {
	w, err := repos(x).writer()
	if err != nil {
		return 0, false, err
	}
	var id int64
	err = w.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ($1,$2,'template') ON CONFLICT (slug) DO NOTHING RETURNING id`, slug, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

func (x workflowRepo) AddVersion(ctx context.Context, wid int64, canonical []byte, sha, note string, by, template int64) (int64, int, error) {
	w, err := repos(x).writer()
	if err != nil {
		return 0, 0, err
	}
	var vid int64
	var ver int
	if err := w.QueryRow(ctx, `INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by,template_version_id) VALUES ($1,(SELECT coalesce(max(version),0)+1 FROM ao.workflow_versions WHERE workflow_id=$1),$2,$3,$4,$5,nullif($6::bigint,0)) RETURNING id, version`,
		wid, canonical, sha, note, by, template).Scan(&vid, &ver); err != nil {
		return 0, 0, err
	}
	_, err = w.Exec(ctx, `UPDATE ao.workflows SET current_version_id=$2 WHERE id=$1`, wid, vid)
	return vid, ver, err
}

func (x workflowRepo) Templates(ctx context.Context) ([]wf.TemplateRow, error) {
	rows, err := x.q.Query(ctx, `SELECT w.slug, w.name, coalesce(v.version,0), coalesce(v.graph::text,''), coalesce(to_char(v.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'),''), coalesce(a.name,''),
		coalesce((SELECT array_agg(p.slug ORDER BY p.slug) FROM ao.projects p JOIN ao.workflows pw ON pw.id=p.workflow_id
			JOIN ao.workflow_versions tv ON tv.id=(SELECT template_version_id FROM ao.workflow_versions s WHERE s.workflow_id=pw.id AND s.template_version_id IS NOT NULL ORDER BY s.version DESC LIMIT 1)
			WHERE tv.workflow_id=w.id AND `+ListedProjectSQL+`),'{}')
		FROM ao.workflows w LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id LEFT JOIN ao.actors a ON a.id=v.created_by WHERE w.kind='template' ORDER BY w.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wf.TemplateRow
	for rows.Next() {
		var t wf.TemplateRow
		var raw string
		if err := rows.Scan(&t.Slug, &t.Name, &t.Version, &raw, &t.Updated, &t.By, &t.Used); err != nil {
			return nil, err
		}
		t.G, _ = graph.Parse([]byte(raw))
		out = append(out, t)
	}
	return out, rows.Err()
}

func (x workflowRepo) Projects(ctx context.Context) ([]wf.ProjectRow, error) {
	rows, err := x.q.Query(ctx, `SELECT p.slug, w.slug, coalesce(v.version,0), coalesce(v.graph::text,''), coalesce(to_char(v.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'),''), coalesce(a.name,''),
		coalesce(t.slug,''), coalesce(f.version,0)
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id AND w.project_id=p.id LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id LEFT JOIN ao.actors a ON a.id=v.created_by
		LEFT JOIN ao.workflow_versions f ON f.id=(SELECT template_version_id FROM ao.workflow_versions s WHERE s.workflow_id=w.id AND s.template_version_id IS NOT NULL ORDER BY s.version DESC LIMIT 1)
		LEFT JOIN ao.workflows t ON t.id=f.workflow_id WHERE `+ListedProjectSQL+` ORDER BY p.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wf.ProjectRow
	for rows.Next() {
		var t wf.ProjectRow
		var raw string
		if err := rows.Scan(&t.Project, &t.Slug, &t.Version, &raw, &t.Updated, &t.By, &t.From, &t.FromVersion); err != nil {
			return nil, err
		}
		t.G, _ = graph.Parse([]byte(raw))
		out = append(out, t)
	}
	return out, rows.Err()
}

func (x workflowRepo) Versions(ctx context.Context, wid int64) ([]wf.VersionRow, error) {
	rows, err := x.q.Query(ctx, `SELECT v.id, v.version, v.note, a.name, to_char(v.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'), left(v.graph_sha256,12), v.graph::text,
		(SELECT count(*) FROM ao.cards c WHERE c.workflow_version_id=v.id AND c.state NOT IN ('idle','done','cancelled')), v.id=w.current_version_id
		FROM ao.workflow_versions v JOIN ao.workflows w ON w.id=v.workflow_id JOIN ao.actors a ON a.id=v.created_by WHERE v.workflow_id=$1 ORDER BY v.version DESC`, wid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wf.VersionRow
	for rows.Next() {
		var v wf.VersionRow
		var raw string
		if rows.Scan(&v.ID, &v.Version, &v.Note, &v.Who, &v.At, &v.SHA, &raw, &v.Pinned, &v.Current) != nil {
			continue
		}
		v.G, _ = graph.Parse([]byte(raw))
		out = append(out, v)
	}
	return out, nil
}

// graphOf reads one version's graph by the query's one argument (nil: none).
func (x workflowRepo) graphOf(ctx context.Context, sql string, args ...any) (*graph.Graph, error) {
	var raw string
	if err := x.q.QueryRow(ctx, sql, args...).Scan(&raw); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return graph.Parse([]byte(raw))
}

func (x workflowRepo) VersionGraph(ctx context.Context, wid int64, n int) (*graph.Graph, error) {
	return x.graphOf(ctx, `SELECT graph::text FROM ao.workflow_versions WHERE workflow_id=$1 AND version=$2`, wid, n)
}

func (x workflowRepo) GraphByID(ctx context.Context, id int64) (*graph.Graph, error) {
	return x.graphOf(ctx, `SELECT graph::text FROM ao.workflow_versions WHERE id=$1`, id)
}

func (x workflowRepo) VersionNo(ctx context.Context, id int64) (int, error) {
	var n int
	err := x.q.QueryRow(ctx, `SELECT version FROM ao.workflow_versions WHERE id=$1`, id).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

func (x workflowRepo) OfProject(ctx context.Context, project string) (string, bool, error) {
	var s string
	err := x.q.QueryRow(ctx, `SELECT w.slug FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id AND w.project_id=p.id WHERE p.slug=$1`, project).Scan(&s)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return s, err == nil, err
}

func (x workflowRepo) Agents(ctx context.Context) ([]wf.Agent, error) {
	rows, err := x.q.Query(ctx, `SELECT name, move_role FROM ao.agents WHERE archived_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wf.Agent
	for rows.Next() {
		var a wf.Agent
		if rows.Scan(&a.Name, &a.MoveRole) == nil {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

func (x workflowRepo) Slots(ctx context.Context) ([]string, error) {
	rows, err := x.q.Query(ctx, `SELECT DISTINCT a.slot FROM `+SlotAnswersSQL+` a`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}
