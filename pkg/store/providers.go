package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/hold"
)

// providerRepo is ao.providers and ao.provider_models (migration 0726 gave a provider its module): the model providers, their models, the key credential each names.
type providerRepo repos

const providerCols = `SELECT p.id, p.name, coalesce(p.module,''), p.wire, p.base_url, p.auth, p.secret_ref_id, p.enabled, p.note, p.module_config, p.last_test_at, coalesce(p.last_test_ok,false), coalesce(p.last_test_text,''), p.last_test_class, p.last_test_detail, p.egress_hosts, coalesce(lr.id,0), lr.ended_at, coalesce(lr.exit_code,0)
	FROM ao.providers p LEFT JOIN LATERAL (SELECT id, ended_at, exit_code FROM ao.runs WHERE provider_id=p.id AND ended_at IS NOT NULL ORDER BY id DESC LIMIT 1) lr ON true`

// lastRun is the newest ended run of a provider: its id, when it ended and its exit code.
type lastRun struct {
	id   int64
	at   *time.Time
	code int
}

// exitKeyRefused is the harness exit code for a provider that refused the key (docs/contract: 11, the engine's "Authentication failed").
const exitKeyRefused = 11

// refusal is the run when the provider refused it: the provider's newest ended run said so. A later run that went through is the newest, and clears it.
func (l lastRun) refusal() integrations.Refusal {
	if l.at == nil || l.code != exitKeyRefused {
		return integrations.Refusal{}
	}
	return integrations.Refusal{Run: l.id, At: *l.at}
}

func (p providerRepo) scan(ctx context.Context, row pgx.Row) (integrations.Provider, error) {
	var pv integrations.Provider
	var auth string
	var ref *int64
	var cfg []byte
	var at *time.Time
	var last lastRun
	if err := row.Scan(&pv.ID, &pv.Name, &pv.Module, &pv.Wire, &pv.BaseURL, &auth, &ref, &pv.Enabled, &pv.Note, &cfg, &at, &pv.LastCheck.OK, &pv.LastCheck.Text, &pv.LastCheck.Class, &pv.LastCheck.Detail, &pv.EgressHosts, &last.id, &last.at, &last.code); err != nil {
		return pv, err
	}
	pv.Refused = last.refusal()
	pv.Auth = integrations.AuthKind(auth)
	if at != nil {
		pv.LastCheck.At = *at
	}
	if err := json.Unmarshal(cfg, &pv.ModuleConfig); err != nil {
		return pv, err
	}
	if ref != nil {
		c, err := credentialRepo(p).named(ctx, *ref)
		if err != nil {
			return pv, err
		}
		pv.Key = &c
	}
	return pv, nil
}

func (p providerRepo) models(ctx context.Context, id int64) ([]integrations.Model, error) {
	rows, err := p.q.Query(ctx, `SELECT pm.model, coalesce(pm.context_tokens,0), coalesce(pm.max_output_tokens,0), pm.vision, pm.enabled,
		0
		FROM ao.provider_models pm WHERE pm.provider_id=$1 AND pm.removed_at IS NULL ORDER BY pm.model`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Model
	for rows.Next() {
		var m integrations.Model
		if err := rows.Scan(&m.ID, &m.ContextTokens, &m.MaxOutputTokens, &m.Vision, &m.Enabled, &m.UsedBy); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, p.countUsedBy(ctx, id, out)
}

// countUsedBy sets each model's UsedBy: the agents whose current version a run would take it for now, so a "Latest" agent counts on the model that is newest, not on its saved id.
func (p providerRepo) countUsedBy(ctx context.Context, id int64, ms []integrations.Model) error {
	var offered []string
	for _, m := range ms {
		if m.Enabled {
			offered = append(offered, m.ID)
		}
	}
	rows, err := p.q.Query(ctx, `SELECT av.model, coalesce(av.model_family,'') FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE av.provider_id=$1`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var model, family string
		if err := rows.Scan(&model, &family); err != nil {
			return err
		}
		model = agents.Effective(model, family, offered)
		for i := range ms {
			if ms[i].ID == model {
				ms[i].UsedBy++
			}
		}
	}
	return rows.Err()
}

// List is every provider by name, with its key credential, its last check and its models.
func (p providerRepo) List(ctx context.Context) ([]integrations.Provider, error) {
	rows, err := p.q.Query(ctx, providerCols+` WHERE p.removed_at IS NULL ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	var out []integrations.Provider
	var refs []*int64
	for rows.Next() {
		var pv integrations.Provider
		var auth string
		var ref *int64
		var cfg []byte
		var at *time.Time
		var last lastRun
		if err := rows.Scan(&pv.ID, &pv.Name, &pv.Module, &pv.Wire, &pv.BaseURL, &auth, &ref, &pv.Enabled, &pv.Note, &cfg, &at, &pv.LastCheck.OK, &pv.LastCheck.Text, &pv.LastCheck.Class, &pv.LastCheck.Detail, &pv.EgressHosts, &last.id, &last.at, &last.code); err != nil {
			rows.Close()
			return nil, err
		}
		pv.Refused = last.refusal()
		pv.Auth = integrations.AuthKind(auth)
		if at != nil {
			pv.LastCheck.At = *at
		}
		if err := json.Unmarshal(cfg, &pv.ModuleConfig); err != nil {
			rows.Close()
			return nil, err
		}
		out, refs = append(out, pv), append(refs, ref)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out { // after the rows are closed: one connection runs one query at a time inside a transaction
		if refs[i] != nil {
			c, err := credentialRepo(p).named(ctx, *refs[i])
			if err != nil {
				return nil, err
			}
			out[i].Key = &c
		}
		if out[i].Models, err = p.models(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get is one provider by name.
func (p providerRepo) Get(ctx context.Context, name string) (integrations.Provider, error) {
	pv, err := p.scan(ctx, p.q.QueryRow(ctx, providerCols+` WHERE p.removed_at IS NULL AND p.name=$1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return pv, contract.Refuse(404, "There is no model provider %q.", name)
	}
	if err != nil {
		return pv, err
	}
	pv.Models, err = p.models(ctx, pv.ID)
	return pv, err
}

// Create inserts the provider.
func (p providerRepo) Create(ctx context.Context, pv integrations.Provider) (integrations.Provider, error) {
	w, err := repos(p).writer()
	if err != nil {
		return pv, err
	}
	cfg, err := json.Marshal(pv.ModuleConfig)
	if err != nil || pv.ModuleConfig == nil {
		cfg = []byte(`{}`)
	}
	err = w.QueryRow(ctx, `INSERT INTO ao.providers(name, module, wire, base_url, auth, enabled, note, module_config, egress_hosts) VALUES ($1, nullif($2,''), $3, $4, $5, $6, $7, $8::jsonb, $9) RETURNING id`,
		pv.Name, pv.Module, pv.Wire, pv.BaseURL, string(pv.Auth), pv.Enabled, pv.Note, string(cfg), pv.EgressHosts).Scan(&pv.ID)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return pv, contract.Refuse(422, "A model provider named %s already exists; pick another name.", pv.Name)
	}
	return pv, err
}

func (p providerRepo) one(ctx context.Context, sql string, args ...any) error {
	w, err := repos(p).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "There is no such model provider.")
	}
	return nil
}

// SetKey names the provider's key credential.
func (p providerRepo) SetKey(ctx context.Context, id, credID int64) error {
	return p.one(ctx, `UPDATE ao.providers SET secret_ref_id=$2, `+hold.Clear+` WHERE id=$1`, id, credID)
}

// SetEnabled switches the provider on or off.
func (p providerRepo) SetEnabled(ctx context.Context, id int64, on bool) error {
	return p.one(ctx, `UPDATE ao.providers SET enabled=$2 WHERE id=$1`, id, on)
}

// RecordCheck keeps the last check. One that passed ends a limit's hold (pkg/hold): a limit that is still on sets it again with the next run.
func (p providerRepo) RecordCheck(ctx context.Context, id int64, c integrations.Check) error {
	return p.one(ctx, `UPDATE ao.providers SET last_test_at=$2, last_test_ok=$3, last_test_text=$4, last_test_class=$5, last_test_detail=$6,
		hold_since=CASE WHEN $3 THEN NULL ELSE hold_since END WHERE id=$1`, id, c.At, c.OK, c.Text, string(c.Class), c.Detail)
}

// SetEgress keeps the hosts a run of the provider may reach besides its environment's (nil: the base URL's host alone).
func (p providerRepo) SetEgress(ctx context.Context, id int64, hosts []string) error {
	return p.one(ctx, `UPDATE ao.providers SET egress_hosts=$2 WHERE id=$1`, id, hosts)
}

// Harnesses is the current harness versions, with the sign-in kinds of their manifests and whether each is proven (contract_ok_at).
func (p providerRepo) Harnesses(ctx context.Context) ([]integrations.Harness, error) {
	rows, err := p.q.Query(ctx, `SELECT name, version, coalesce(manifest->'auth','[]'::jsonb), contract_ok_at IS NOT NULL FROM ao.harness_versions WHERE is_current ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Harness
	for rows.Next() {
		var h integrations.Harness
		var auth []byte
		if err := rows.Scan(&h.Name, &h.Version, &auth, &h.Proven); err != nil {
			return nil, err
		}
		if json.Unmarshal(auth, &h.Auth) != nil {
			h.Auth = nil // a manifest whose auth is not a list accepts nothing (pkg/ready pair refuses it the same way)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// PutModel adds the model, or sets its limits, vision and enabled.
func (p providerRepo) PutModel(ctx context.Context, id int64, m integrations.Model) error {
	w, err := repos(p).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `INSERT INTO ao.provider_models(provider_id, model, context_tokens, max_output_tokens, vision, enabled) VALUES ($1,$2,nullif($3,0),nullif($4,0),$5,$6)
		ON CONFLICT (provider_id, model) DO UPDATE SET removed_at=NULL, context_tokens=EXCLUDED.context_tokens, max_output_tokens=EXCLUDED.max_output_tokens, vision=EXCLUDED.vision, enabled=EXCLUDED.enabled`,
		id, m.ID, m.ContextTokens, m.MaxOutputTokens, m.Vision, m.Enabled)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23503" {
		return contract.Refuse(404, "There is no such model provider.")
	}
	return err
}

// RemoveModel is the tombstone of the model (removed_at): agent versions and runs that used it keep naming it. Adding the same model again brings it back (PutModel).
func (p providerRepo) RemoveModel(ctx context.Context, id int64, model string) error {
	w, err := repos(p).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.provider_models SET removed_at=now() WHERE provider_id=$1 AND model=$2 AND removed_at IS NULL`, id, model)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "The provider has no model %s.", model)
	}
	return nil
}

// UsedBy is the agents whose current version is on the provider, with a model on that model (the agent's own model or its subagent model; a "Latest" agent holds no one model, so removing one leaves it be); older versions are history and hold
// nothing. An archived agent holds it too (UseArchivedAgent: an unarchive must not land on a removed model).
func (p providerRepo) UsedBy(ctx context.Context, id int64, model string) ([]integrations.Use, error) {
	rows, err := p.q.Query(ctx, `SELECT DISTINCT a.name, a.archived_at IS NOT NULL FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id
		WHERE av.provider_id=$1 AND ($2='' OR (av.model=$2 AND av.model_family IS NULL) OR av.subagent_model=$2) ORDER BY a.name`, id, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Use
	for rows.Next() {
		var n string
		var archived bool
		if err := rows.Scan(&n, &archived); err != nil {
			return nil, err
		}
		out = append(out, listerUse(map[bool]string{false: "agent", true: "archived_agent"}[archived], n))
	}
	return out, rows.Err()
}

// LiveRuns is the runs that are going on the provider (with a model, on that model): a run holds the row it started on, so none may be going when it is removed.
func (p providerRepo) LiveRuns(ctx context.Context, id int64, model string) ([]integrations.Use, error) {
	rows, err := p.q.Query(ctx, `SELECT r.id, r.run_key, coalesce(pr.slug,'') FROM ao.runs r LEFT JOIN ao.projects pr ON pr.id=r.project_id
		WHERE r.provider_id=$1 AND ($2='' OR r.model=$2) AND r.status IN ('starting','running') ORDER BY r.id`, id, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Use
	for rows.Next() {
		var rid int64
		var u integrations.Use
		if err := rows.Scan(&rid, &u.Name, &u.Project); err != nil {
			return nil, err
		}
		u.Kind, u.Href = integrations.UseLiveRun, "/runs/"+strconv.FormatInt(rid, 10)
		out = append(out, u)
	}
	return out, rows.Err()
}

// Remove is the tombstone of the provider and of its models (removed_at): agent versions and runs that used it keep its row, so they still show its name.
func (p providerRepo) Remove(ctx context.Context, id int64) error {
	w, err := repos(p).writer()
	if err != nil {
		return err
	}
	if _, err = w.Exec(ctx, `UPDATE ao.provider_models SET removed_at=now() WHERE provider_id=$1 AND removed_at IS NULL`, id); err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.providers SET removed_at=now() WHERE id=$1 AND removed_at IS NULL`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return contract.Refuse(404, "There is no such model provider.")
	}
	return err
}
