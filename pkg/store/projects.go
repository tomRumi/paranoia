package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The SQL of the Projects screens (the list, New project, the project's page), so the screens hold none.

// ProjectHead is what the top of a project's page shows of its row.
type ProjectHead struct {
	ID                     int64
	Prefix, Kind, Workflow string
	From                   string // the template and version the project's workflow was last copied from ("software v2"); "" for none
	Newer, Archived        bool   // the template has a newer version than the copy; the project is archived
	Active                 bool   // the project is switched on: its cards start runs
	Repo                   string // the repository the connector config names: the one a delete removes
}

// ProjectHeadOf is the head of the project with this slug; pgx.ErrNoRows when there is none.
func ProjectHeadOf(ctx context.Context, q Querier, slug string) (ProjectHead, error) {
	var h ProjectHead
	err := q.QueryRow(ctx, `SELECT p.id, p.prefix, p.kind, w.slug, coalesce(t.slug || ' v' || f.version, ''), coalesce(t.current_version_id <> f.id, false), p.archived_at IS NOT NULL, p.active, coalesce(p.connector_config->>'repo','')
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id
		LEFT JOIN ao.workflow_versions f ON f.id=(SELECT template_version_id FROM ao.workflow_versions s WHERE s.workflow_id=w.id AND s.template_version_id IS NOT NULL ORDER BY s.version DESC LIMIT 1)
		LEFT JOIN ao.workflows t ON t.id=f.workflow_id WHERE p.slug=$1`, slug).Scan(&h.ID, &h.Prefix, &h.Kind, &h.Workflow, &h.From, &h.Newer, &h.Archived, &h.Active, &h.Repo)
	return h, err
}

// ProvisionStep is one step of a project's creation (or of a delete that stopped part way: its name starts with purge_).
type ProvisionStep struct{ Name, Status, Detail, At string }

// ProvisionSteps are the steps recorded for the project, by name.
func ProvisionSteps(ctx context.Context, q Querier, project int64) ([]ProvisionStep, error) {
	rows, err := q.Query(ctx, `SELECT step, status, detail, to_char(at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI "UTC"') FROM ao.project_provision WHERE project_id=$1 ORDER BY step`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (x ProvisionStep, err error) {
		return x, r.Scan(&x.Name, &x.Status, &x.Detail, &x.At)
	})
}

// TemplateWorkflows are the slugs of the workflow templates a project can start from.
func TemplateWorkflows(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT slug FROM ao.workflows WHERE kind='template' ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ProjectRow is one row of the Projects list.
type ProjectRow struct {
	Slug, Workflow string
	Active         bool
	Open           int // cards not done
}

// ProjectList are the projects people work in (not the system project, not archived), with their open cards.
func ProjectList(ctx context.Context, q Querier) ([]ProjectRow, error) {
	rows, err := q.Query(ctx, `SELECT p.slug, wf.slug, p.active, (SELECT count(*) FROM ao.cards c WHERE c.project_id=p.id AND c.state<>'done' AND c.backlog_list<>'closed')
		FROM ao.projects p JOIN ao.workflows wf ON wf.id=p.workflow_id WHERE `+ListedProjectSQL+` ORDER BY p.slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (x ProjectRow, err error) {
		return x, r.Scan(&x.Slug, &x.Workflow, &x.Active, &x.Open)
	})
}

// ArchivedProjects are the slugs of the archived projects (the way back to Unarchive or Delete).
func ArchivedProjects(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT slug FROM ao.projects WHERE archived_at IS NOT NULL AND kind <> 'system' ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ProjectExists says whether a project with this slug exists (archived or not).
func ProjectExists(ctx context.Context, q Querier, slug string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.projects WHERE slug=$1)`, slug).Scan(&ok)
	return ok, err
}

// SwitchOnTx switches a project on inside the caller's transaction and writes the history row in it: the one place a project goes from off to on (the overview's Switch on and the Settings
// Active box both come here), so a switch never lacks its audit row. It reports whether the project changed: one already on is left as it is and writes no row.
// The caller has checked the project is ready, and commits.
func SwitchOnTx(ctx context.Context, tx DBTX, project int64, slug string, by int64, from string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE ao.projects SET active=true WHERE id=$1 AND NOT active`, project)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config','project.settings',$2,$3)`, by, project, "switched "+slug+" on from "+from)
	return err == nil, err
}

// SwitchOn is SwitchOnTx in a transaction of its own: the switch and its history row are both written or neither.
func SwitchOn(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, project int64, slug string, by int64, from string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := SwitchOnTx(ctx, tx, project, slug, by, from); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MemoryConnectedSQL is whether this instance has a memory service connected: its project_memory server row, which `ao memory seed` (or `ao seed` with AO_MEMORY_URL) writes.
// Paranoia works without one (owner, 2026-12-17); the same row turns memory on for a run (pkg/ready) and adds the memory step to a project's creation (ProjectSteps).
const MemoryConnectedSQL = `EXISTS (SELECT 1 FROM ao.mcp_servers WHERE name='project_memory' AND removed_at IS NULL)`

// ProjectSteps are a project's creation steps in their order: its memory namespace where a memory service is connected, then its vault folder.
func ProjectSteps(ctx context.Context, q Querier) []string {
	var on bool
	q.QueryRow(ctx, `SELECT `+MemoryConnectedSQL).Scan(&on)
	if on {
		return []string{"memory", "vault"}
	}
	return []string{"vault"}
}

// ProjectIncomplete is whether one of the project's creation steps (ProjectSteps) has not run or did not end ok.
func ProjectIncomplete(ctx context.Context, q Querier, project int64) (bool, error) {
	steps := ProjectSteps(ctx, q)
	var made int
	err := q.QueryRow(ctx, `SELECT count(*) FROM ao.project_provision WHERE project_id=$1 AND step = ANY($2) AND status='ok'`, project, steps).Scan(&made)
	return made < len(steps), err
}
