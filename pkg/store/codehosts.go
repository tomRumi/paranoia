package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// codeHostRepo is ao.code_hosts (migration 0730) and the projects' picks of a host (projects.code_host_id, repo).
type codeHostRepo repos

const codeHostCols = `SELECT h.id, h.name, h.module, h.web_url, h.api_url, h.bundled, h.host_config, h.token_ref_id, h.webhook_ref_id, h.bot_login, h.scopes,
	h.last_check_at, coalesce(h.last_check_ok,false), h.last_check_text, h.last_check_class, h.last_check_detail FROM ao.code_hosts h`

type codeHostRow struct {
	h           integrations.CodeHost
	token, hook *int64
}

func scanCodeHost(row pgx.Row) (codeHostRow, error) {
	var r codeHostRow
	var hc []byte
	var at *time.Time
	if err := row.Scan(&r.h.ID, &r.h.Name, &r.h.Module, &r.h.WebURL, &r.h.APIURL, &r.h.Bundled, &hc, &r.token, &r.hook, &r.h.Bot, &r.h.Scopes, &at, &r.h.LastCheck.OK, &r.h.LastCheck.Text, &r.h.LastCheck.Class, &r.h.LastCheck.Detail); err != nil {
		return r, err
	}
	if at != nil {
		r.h.LastCheck.At = *at
	}
	if err := json.Unmarshal(hc, &r.h.HostConfig); err != nil {
		return r, err
	}
	return r, nil
}

// fill reads the credentials and the projects of a scanned row (after its rows are closed: one connection runs one query at a time inside a transaction).
func (c codeHostRepo) fill(ctx context.Context, r codeHostRow) (integrations.CodeHost, error) {
	h := r.h
	for _, x := range []struct {
		id  *int64
		dst **integrations.Credential
	}{{r.token, &h.Token}, {r.hook, &h.WebhookSecret}} {
		if x.id != nil {
			cr, err := credentialRepo(c).named(ctx, *x.id)
			if err != nil {
				return h, err
			}
			*x.dst = &cr
		}
	}
	rows, err := c.q.Query(ctx, `SELECT slug, coalesce(webhook_ok,false) FROM ao.projects WHERE code_host_id=$1 ORDER BY slug`, h.ID)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var slug string
		var hooked bool
		if err := rows.Scan(&slug, &hooked); err != nil {
			return h, err
		}
		if hooked {
			h.Hooked = append(h.Hooked, slug)
		}
		h.Projects = append(h.Projects, integrations.Use{Kind: integrations.UseCodeHost, Name: slug, Project: slug, Href: "/projects/" + slug + "/settings"})
	}
	return h, rows.Err()
}

// List is every host by name.
func (c codeHostRepo) List(ctx context.Context) ([]integrations.CodeHost, error) {
	rows, err := c.q.Query(ctx, codeHostCols+` WHERE h.removed_at IS NULL ORDER BY h.name`)
	if err != nil {
		return nil, err
	}
	var raw []codeHostRow
	for rows.Next() {
		r, err := scanCodeHost(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]integrations.CodeHost, 0, len(raw))
	for _, r := range raw {
		h, err := c.fill(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

// Get is one host by name.
func (c codeHostRepo) Get(ctx context.Context, name string) (integrations.CodeHost, error) {
	r, err := scanCodeHost(c.q.QueryRow(ctx, codeHostCols+` WHERE h.removed_at IS NULL AND h.name=$1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return integrations.CodeHost{}, contract.Refuse(404, "There is no code host %q.", name)
	}
	if err != nil {
		return integrations.CodeHost{}, err
	}
	return c.fill(ctx, r)
}

// Register inserts the host.
func (c codeHostRepo) Register(ctx context.Context, by int64, h integrations.CodeHost) (integrations.CodeHost, error) {
	w, err := repos(c).writer()
	if err != nil {
		return h, err
	}
	hc, err := json.Marshal(h.HostConfig)
	if err != nil {
		return h, err
	}
	err = w.QueryRow(ctx, `INSERT INTO ao.code_hosts(name, module, web_url, api_url, bundled, host_config, written_by) VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7) RETURNING id`,
		h.Name, h.Module, h.WebURL, h.APIURL, h.Bundled, string(hc), by).Scan(&h.ID)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return h, contract.Refuse(422, "A code host named %s is already registered; pick another name, or set its token on its card.", h.Name)
	}
	return h, err
}

func (c codeHostRepo) exec(ctx context.Context, sql string, args ...any) error {
	w, err := repos(c).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "There is no such code host or project.")
	}
	return nil
}

// SetToken names the host's token credential.
func (c codeHostRepo) SetToken(ctx context.Context, id, credID int64) error {
	return c.exec(ctx, `UPDATE ao.code_hosts SET token_ref_id=$2 WHERE id=$1`, id, credID)
}

// SetWebhookSecret names the webhook secret's row, declaring it when no row holds the entry.
func (c codeHostRepo) SetWebhookSecret(ctx context.Context, id int64, mount string) (integrations.Credential, error) {
	w, err := repos(c).writer()
	if err != nil {
		return integrations.Credential{}, err
	}
	want := integrations.WebhookSecret(mount)
	var ref int64
	err = w.QueryRow(ctx, `SELECT id FROM ao.secret_refs WHERE bao_path=$1 AND bao_field=$2 AND removed_at IS NULL ORDER BY id LIMIT 1`, want.Vault.FullPath(), want.Vault.Field).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		err = w.QueryRow(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only, kind, label) VALUES ($1,$2,$3,false,'managed',$4) RETURNING id`,
			want.Name, want.Vault.FullPath(), want.Vault.Field, want.Label).Scan(&ref)
	}
	if err != nil {
		return integrations.Credential{}, err
	}
	if err := c.exec(ctx, `UPDATE ao.code_hosts SET webhook_ref_id=$2 WHERE id=$1`, id, ref); err != nil {
		return integrations.Credential{}, err
	}
	return credentialRepo(c).named(ctx, ref)
}

// RecordCheck keeps the last host_check and the module's current host_config, in one statement.
func (c codeHostRepo) RecordCheck(ctx context.Context, id int64, k integrations.Check, bot string, scopes []string, hc integrations.HostConfig) error {
	raw, err := json.Marshal(hc)
	if err != nil {
		return err
	}
	return c.exec(ctx, `UPDATE ao.code_hosts SET last_check_at=$2, last_check_ok=$3, last_check_text=$4, bot_login=$5, scopes=$6, host_config=$7::jsonb, last_check_class=$8, last_check_detail=$9 WHERE id=$1`, id, k.At, k.OK, k.Text, bot, scopes, string(raw), string(k.Class), k.Detail)
}

// Remove is the tombstone of the host (removed_at). A project assigned to it is the caller's to release first (Unassign): the host row stays for the history either way.
func (c codeHostRepo) Remove(ctx context.Context, id int64) error {
	return c.exec(ctx, `UPDATE ao.code_hosts SET removed_at=now() WHERE id=$1 AND removed_at IS NULL`, id)
}

// Project is the project's code-host state.
func (c codeHostRepo) Project(ctx context.Context, slug string) (integrations.ProjectCode, error) {
	var p integrations.ProjectCode
	var conn, host, repo *string
	var raw []byte
	err := c.q.QueryRow(ctx, `SELECT p.id, p.slug, p.connector, p.connector_config, h.name, p.repo, p.webhook_ok, p.webhook_text FROM ao.projects p LEFT JOIN ao.code_hosts h ON h.id=p.code_host_id WHERE p.slug=$1`, slug).
		Scan(&p.Project.ProjectID, &p.Project.Project, &conn, &raw, &host, &repo, &p.Webhook, &p.WebhookText)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, contract.Refuse(404, "There is no project %q.", slug)
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(raw, &p.Config); err != nil || p.Config == nil {
		p.Config = map[string]any{}
	}
	for _, x := range []struct {
		src *string
		dst *string
	}{{conn, &p.Connector}, {host, &p.Host}, {repo, &p.Repo}} {
		if x.src != nil {
			*x.dst = *x.src
		}
	}
	return p, nil
}

// AssignToProject makes the project's connector the host's.
func (c codeHostRepo) AssignToProject(ctx context.Context, slug string, hostID int64, repo string, cfg map[string]any) error {
	b, err := json.Marshal(cfg)
	if err != nil || cfg == nil {
		return contract.Refuse(500, "the connector config cannot be written as JSON")
	}
	return c.exec(ctx, `UPDATE ao.projects p SET code_host_id=h.id, repo=$3, connector=h.module, connector_config=$4::jsonb FROM ao.code_hosts h WHERE p.slug=$1 AND h.id=$2 AND h.removed_at IS NULL`,
		slug, hostID, strings.TrimSpace(repo), string(b))
}

// RecordWebhook keeps the last try at the project's webhook.
func (c codeHostRepo) RecordWebhook(ctx context.Context, slug string, ok bool, text string) error {
	return c.exec(ctx, `UPDATE ao.projects SET webhook_ok=$2, webhook_text=$3 WHERE slug=$1`, slug, ok, text)
}

// Unassign clears the project's host.
func (c codeHostRepo) Unassign(ctx context.Context, slug string) error {
	return c.exec(ctx, `UPDATE ao.projects SET code_host_id=NULL, repo=NULL, webhook_ok=NULL, webhook_text='' WHERE slug=$1`, slug)
}
