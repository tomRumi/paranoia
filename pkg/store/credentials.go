package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// credentialRepo is ao.secret_refs (migration 0725 gave each row its class): names of vault entries, never a value.
type credentialRepo repos

// credentialCols reads a row with the scope its path gives it: projects/<slug>/... is that project's (the project's id when it still exists), anything else is shared.
const credentialCols = `SELECT r.id, r.name, r.bao_path, r.bao_field, r.connector_only, r.kind, r.label, coalesce(p.id, 0), CASE WHEN split_part(r.bao_path,'/',1)='projects' THEN split_part(r.bao_path,'/',2) ELSE '' END
	FROM (SELECT * FROM ao.secret_refs WHERE session_chat IS NULL) r LEFT JOIN ao.projects p ON split_part(r.bao_path,'/',1)='projects' AND p.slug=split_part(r.bao_path,'/',2)`

func scanCredential(row pgx.Row) (integrations.Credential, error) {
	var c integrations.Credential
	var path, kind string
	if err := row.Scan(&c.ID, &c.Name, &path, &c.Vault.Field, &c.ConnectorOnly, &kind, &c.Label, &c.Scope.ProjectID, &c.Scope.Project); err != nil {
		return c, err
	}
	c.Class = integrations.CredentialClass(kind)
	m, p, err := integrations.SplitVaultPath(path)
	if err != nil {
		return c, err
	}
	c.Vault.Mount, c.Vault.Path = m, p
	return c, nil
}

// List is the rows the filter lets through, by vault path and field.
func (c credentialRepo) List(ctx context.Context, f integrations.CredentialFilter) ([]integrations.Credential, error) {
	var classes []string
	for _, k := range f.Classes {
		classes = append(classes, string(k))
	}
	if len(classes) == 0 {
		for _, k := range integrations.CredentialClasses {
			if k != integrations.ClassManaged {
				classes = append(classes, string(k))
			}
		}
	}
	if f.IncludeManaged {
		classes = append(classes, string(integrations.ClassManaged))
	}
	scope, slug := "", ""
	if f.Scope != nil {
		scope, slug = "global", ""
		if !f.Scope.Global() {
			scope, slug = "project", f.Scope.Project
		}
	}
	rows, err := c.q.Query(ctx, credentialCols+` WHERE r.removed_at IS NULL AND r.kind = ANY($1)
		AND ($2 = '' OR ($2 = 'global' AND split_part(r.bao_path,'/',1) <> 'projects') OR ($2 = 'project' AND split_part(r.bao_path,'/',1) = 'projects' AND split_part(r.bao_path,'/',2) = $3))
		ORDER BY r.bao_path, r.bao_field, r.name`, classes, scope, slug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Credential
	for rows.Next() {
		cr, err := scanCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cr)
	}
	return out, rows.Err()
}

func (c credentialRepo) one(ctx context.Context, where string, key any, what string) (integrations.Credential, error) {
	cr, err := scanCredential(c.q.QueryRow(ctx, credentialCols+` WHERE `+where, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return cr, contract.Refuse(404, "there is no credential %s", what)
	}
	return cr, err
}

// Get is one row by name.
func (c credentialRepo) Get(ctx context.Context, name string) (integrations.Credential, error) {
	return c.one(ctx, `r.name=$1 AND r.removed_at IS NULL`, name, name)
}

// ByID is one live row by id: what a picker may pick. A removed row is a 404, as it is by name (Get).
func (c credentialRepo) ByID(ctx context.Context, id int64) (integrations.Credential, error) {
	return c.one(ctx, `r.id=$1 AND r.removed_at IS NULL`, id, "with that id")
}

// named is the row an object's version still names, removed or not: a provider, host or skill source keeps the row it was saved with, so its page still shows the name. Never a pick.
func (c credentialRepo) named(ctx context.Context, id int64) (integrations.Credential, error) {
	return c.one(ctx, `r.id=$1`, id, "with that id")
}

// Declare inserts the rows, with their class and label and who declared them.
func (c credentialRepo) Declare(ctx context.Context, by int64, rows []integrations.Credential) ([]integrations.Credential, error) {
	w, err := repos(c).writer()
	if err != nil {
		return nil, err
	}
	out := make([]integrations.Credential, 0, len(rows))
	for _, r := range rows {
		err := w.QueryRow(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only, kind, label, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
			r.Name, r.Vault.FullPath(), r.Vault.Field, r.ConnectorOnly, string(r.Class), r.Label, by).Scan(&r.ID)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return nil, contract.Refuse(422, "A credential or field named %s already exists; give it a value on its line, or pick another name.", r.Name)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// RemoveEntry is the tombstone of every row of the vault entry (removed_at): a provider, host or environment version that named it keeps the row, so it still shows the name. The
// value itself is destroyed in the vault by the caller.
func (c credentialRepo) RemoveEntry(ctx context.Context, fullPath string) (int, error) {
	w, err := repos(c).writer()
	if err != nil {
		return 0, err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.secret_refs SET removed_at=now() WHERE bao_path=$1 AND removed_at IS NULL`, fullPath)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// UsedBy is one query over every place that names a credential: providers, code hosts (their token and webhook secret), MCP servers (rw, ro and the basic user), skill sources, the projects' connectors (a connector configured by hand names it in its config; a project on a code host uses the host's token, whatever config the row kept for a rollback), the
// current version of each environment, and an older version a live run still started from (the broker re-reads runs.env_version_id at each hand-out, filesStillGranted). Templated MCP credentials (cred_path) resolve only to managed rows, so they are not uses (design M3 §3.2).
func (c credentialRepo) UsedBy(ctx context.Context, refs []integrations.Credential) (map[int64][]integrations.Use, error) {
	out := map[int64][]integrations.Use{}
	if len(refs) == 0 {
		return out, nil
	}
	ids, names := make([]int64, 0, len(refs)), make([]string, 0, len(refs))
	for _, r := range refs {
		ids, names = append(ids, r.ID), append(names, r.Name)
	}
	rows, err := c.q.Query(ctx, `SELECT r.id, u.kind, u.name, u.project, u.href FROM unnest($1::bigint[], $2::text[]) AS r(id, name) JOIN LATERAL (
		SELECT 'provider' AS kind, pr.name, '' AS project, '/integrations/providers/'||pr.name AS href FROM ao.providers pr WHERE pr.removed_at IS NULL AND pr.secret_ref_id=r.id
		UNION ALL SELECT 'code_host', h.name, '', '/integrations/code-hosts#host-'||h.name FROM ao.code_hosts h WHERE h.removed_at IS NULL AND r.id IN (h.token_ref_id, h.webhook_ref_id)
		UNION ALL SELECT 'tool_server', m.name, '', '/integrations/tools/'||m.name FROM ao.mcp_servers m WHERE m.removed_at IS NULL AND r.id IN (m.rw_secret_ref_id, m.ro_secret_ref_id, m.user_secret_ref_id)
		UNION ALL SELECT 'skill_source', ss.name, '', '/integrations/skills/'||ss.name FROM ao.skill_sources ss WHERE ss.removed_at IS NULL AND ss.credential_id=r.id
		UNION ALL SELECT 'connector', p.slug, p.slug, '/projects/'||p.slug||'/settings' FROM ao.projects p,
			jsonb_each_text(CASE WHEN jsonb_typeof(p.connector_config->'secrets')='object' THEN p.connector_config->'secrets' ELSE '{}' END) s WHERE p.code_host_id IS NULL AND s.value=r.name
		UNION ALL SELECT 'connector', p.slug, p.slug, '/projects/'||p.slug||'/settings' FROM ao.projects p JOIN ao.code_hosts h ON h.id=p.code_host_id WHERE h.removed_at IS NULL AND h.token_ref_id=r.id
		UNION ALL SELECT 'env_file', e.name, coalesce(pp.slug,''), CASE WHEN pp.slug IS NULL THEN '/integrations/defaults/'||e.name ELSE '/projects/'||pp.slug||'/secrets' END
			FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id LEFT JOIN ao.projects pp ON pp.id=e.project_id, jsonb_array_elements(ev.secrets) x
			WHERE (x->>'secret_ref_id')::bigint=r.id
		UNION ALL SELECT 'live_run', ru.run_key, coalesce(pp.slug,''), '/runs/'||ru.id
			FROM ao.runs ru JOIN ao.env_versions ev ON ev.id=ru.env_version_id JOIN ao.envs e ON e.id=ev.env_id LEFT JOIN ao.projects pp ON pp.id=e.project_id, jsonb_array_elements(ev.secrets) x
			WHERE ru.status IN ('starting','running') AND ev.id IS DISTINCT FROM e.current_version_id AND (x->>'secret_ref_id')::bigint=r.id
	) u ON true ORDER BY r.id, u.kind, u.name`, ids, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var u integrations.Use
		var kind string
		if err := rows.Scan(&id, &kind, &u.Name, &u.Project, &u.Href); err != nil {
			return nil, err
		}
		u.Kind = integrations.UseKind(kind)
		out[id] = append(out[id], u)
	}
	return out, rows.Err()
}

// projectRepo reads ao.projects as scopes.
type projectRepo repos

// Scopes is every project, by slug.
func (p projectRepo) Scopes(ctx context.Context) ([]integrations.Scope, error) {
	rows, err := p.q.Query(ctx, `SELECT id, slug FROM ao.projects ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Scope
	for rows.Next() {
		var s integrations.Scope
		if err := rows.Scan(&s.ProjectID, &s.Project); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Scope is one project's.
func (p projectRepo) Scope(ctx context.Context, slug string) (integrations.Scope, error) {
	s := integrations.Scope{Project: slug}
	err := p.q.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, slug).Scan(&s.ProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return integrations.Scope{}, contract.Refuse(404, "there is no project %q", slug)
	}
	return s, err
}
