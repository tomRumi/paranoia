package store

import (
	"context"
	"fmt"
)

// ProjectWorkflowSlug is the slug of a project's own workflow (design fn-projenv 11): templates keep their names, so slugs stay unique across both kinds.
func ProjectWorkflowSlug(projectSlug string) string { return "project-" + projectSlug }

// GiveProjectWorkflow makes the project's own workflow (project-<slug>, kind project) and points the project at it. Its version 1 is a copy of the current version of the
// template named (graph and sha byte for byte, template_version_id set, note "copied from template <slug> vN"); a template with no saved version gives a workflow with none,
// and the project stays as Create left it (inactive until it can run). Run it in the transaction that inserts the project: projects_own_workflow (0704) is checked at commit,
// so the project row may point at the template until this runs. by 0 keeps the template version's author.
func GiveProjectWorkflow(ctx context.Context, q Execer, projectID int64, template string, by int64) (wfID int64, err error) {
	var tpl int64
	var slug string
	if err := q.QueryRow(ctx, `SELECT t.id, p.slug FROM ao.workflows t, ao.projects p WHERE t.slug=$1 AND t.kind='template' AND p.id=$2`, template, projectID).Scan(&tpl, &slug); err != nil {
		return 0, fmt.Errorf("there is no template workflow %q (or no project %d) to copy: %w", template, projectID, err)
	}
	if err := q.QueryRow(ctx, `INSERT INTO ao.workflows(slug, name, kind, project_id) SELECT $1, name, 'project', $2 FROM ao.workflows WHERE id=$3 RETURNING id`,
		ProjectWorkflowSlug(slug), projectID, tpl).Scan(&wfID); err != nil {
		return 0, fmt.Errorf("the project %s cannot get its own workflow: %w", slug, err)
	}
	if _, err := q.Exec(ctx, `WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by, template_version_id)
		SELECT $1, 1, tv.graph, tv.graph_sha256, 'copied from template ' || t.slug || ' v' || tv.version, coalesce(nullif($3::bigint, 0), tv.created_by), tv.id
		FROM ao.workflows t JOIN ao.workflow_versions tv ON tv.id = t.current_version_id WHERE t.id=$2 RETURNING id)
		UPDATE ao.workflows SET current_version_id = v.id FROM v WHERE ao.workflows.id = $1`, wfID, tpl, by); err != nil {
		return 0, err
	}
	_, err = q.Exec(ctx, `UPDATE ao.projects SET workflow_id=$2 WHERE id=$1`, projectID, wfID)
	return wfID, err
}
