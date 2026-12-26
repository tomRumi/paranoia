package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
)

// AgentUnit is the Postgres agents.UnitOfWork: the SQL of an agent's instructions and Config and of the common and project instructions (design v3 M5).
type AgentUnit struct {
	DB *pgxpool.Pool
}

// Do runs fn in one transaction and commits it only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (u AgentUnit) Do(ctx context.Context, fn func(context.Context, agents.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	tx, err := u.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := fn(ctx, agentRepos{q: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read is the repositories on the pool; their writes fail with integrations.ErrReadOnly.
func (u AgentUnit) Read() agents.Repos { return agentRepos{q: u.DB, readOnly: true} }

type agentRepos repos

func (r agentRepos) History() integrations.HistoryRepo    { return historyRepo(r) }
func (r agentRepos) Agents() agents.AgentRepo             { return agentRepo(r) }
func (r agentRepos) Instructions() agents.InstructionRepo { return instructionRepo(r) }

type agentRepo repos

func (a agentRepo) Current(ctx context.Context, name string) (agents.Version, error) {
	var v agents.Version
	lock := " FOR UPDATE OF a" // a unit's reads of the current version hold it until the unit ends; outside one nothing is held
	if a.readOnly {
		lock = ""
	}
	err := a.q.QueryRow(ctx, `SELECT a.id, a.name, av.version, av.instructions_md, av.provider_id, pr.name, av.model, coalesce(av.model_family,''), coalesce(av.subagent_model,''), av.effort, av.harness_name, coalesce(av.max_turns,0), av.skills, av.skill_write, av.permissions, av.open_web, av.accept_token_exposure, av.no_tool_servers, av.browser, av.note
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.name=$1 AND a.archived_at IS NULL`+lock, name).
		Scan(&v.AgentID, &v.Name, &v.Version, &v.Instructions, &v.ProviderID, &v.Provider, &v.Model, &v.ModelFamily, &v.SubagentModel, &v.Effort, &v.Harness, &v.MaxTurns, &v.Skills, &v.SkillWrite, &v.Permissions, &v.OpenWeb, &v.AcceptTokenExposure, &v.NoToolServers, &v.Browser, &v.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, contract.Refuse(404, "There is no agent %q.", name)
	}
	return v, err
}

// nullIfEmpty: an empty subagent model is NULL in the table (no model), so its foreign key is not asked.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (a agentRepo) Save(ctx context.Context, v agents.Version, by int64) error {
	w, err := repos(a).writer()
	if err != nil {
		return err
	}
	var id int64 // default_env_id is no agent setting (a run's env is its project's, the engine resolves it: design fn-projenv 7); the column is carried from the previous version untouched until 0702 drops it, so the 0701 reverse still finds it
	err = w.QueryRow(ctx, `INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,subagent_model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,note,created_by,model_family)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,(SELECT av.default_env_id FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.id=$1),NULLIF($10,0),$11,$12,$13,$14,$15,$16,$17,$18,$19,$20) RETURNING id`, v.AgentID, v.Version, v.Instructions, hashOf(v.Instructions), v.ProviderID, v.Model, nullIfEmpty(v.SubagentModel), v.Effort, v.Harness,
		v.MaxTurns, v.Skills, v.SkillWrite, v.Permissions, v.OpenWeb, v.AcceptTokenExposure, v.NoToolServers, v.Browser, v.Note, by, nullIfEmpty(v.ModelFamily)).Scan(&id)
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `UPDATE ao.agents SET current_version_id=$2 WHERE id=$1`, v.AgentID, id)
	return err
}

func (a agentRepo) NameUse(ctx context.Context, name string) (string, error) {
	var use string
	err := a.q.QueryRow(ctx, `SELECT coalesce((SELECT CASE WHEN archived_at IS NULL THEN $2 ELSE $3 END FROM ao.agents WHERE name=$1), (SELECT $4 FROM ao.actors WHERE name=$1), '')`,
		name, agents.UseAgent, agents.UseArchived, agents.UseActor).Scan(&use)
	return use, err
}

// Create makes the agent's actor and its row with no version: the caller saves version 1 (Save) in the same unit, which makes it current. The row has the columns the seed's import writes
// (pkg/seed/import.go agents) and no more.
func (a agentRepo) Create(ctx context.Context, name, roleSummary, moveRole string) (int64, error) {
	w, err := repos(a).writer()
	if err != nil {
		return 0, err
	}
	var id int64
	if err := w.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('agent',$1) RETURNING id`, name).Scan(&id); err != nil {
		return 0, err
	}
	_, err = w.Exec(ctx, `INSERT INTO ao.agents(id,name,role_summary,move_role) VALUES ($1,$2,$3,$4)`, id, name, roleSummary, moveRole)
	return id, err
}

func (a agentRepo) List(ctx context.Context) ([]agents.Summary, error) {
	rows, err := a.q.Query(ctx, `SELECT a.name, a.role_summary, a.move_role, pr.name, av.model, av.harness_name, av.version, coalesce(av.model_family,''), av.accept_token_exposure, pr.auth, `+OfferedModelsSQL+`
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.archived_at IS NULL ORDER BY a.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (x agents.Summary, err error) {
		var offered []string
		var accepted bool
		var auth string
		err = row.Scan(&x.Name, &x.RoleSummary, &x.MoveRole, &x.Provider, &x.Model, &x.Harness, &x.Version, &x.ModelFamily, &accepted, &auth, &offered)
		x.TokenExposed = accepted && integrations.TokenInContainer(integrations.AuthKind(auth))
		x.Label, x.Model = agents.ModelLabel(x.Model, x.ModelFamily, offered), agents.Effective(x.Model, x.ModelFamily, offered)
		return
	})
}

func (a agentRepo) MoveRoleOf(ctx context.Context, name string) (string, error) {
	var role string
	err := a.q.QueryRow(ctx, `SELECT move_role FROM ao.agents WHERE name=$1`, name).Scan(&role)
	return role, err
}

func (a agentRepo) MoveRoles(ctx context.Context) ([]string, error) {
	rows, err := a.q.Query(ctx, `SELECT DISTINCT move_role FROM ao.agents WHERE archived_at IS NULL AND move_role<>'' ORDER BY move_role`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (a agentRepo) Versions(ctx context.Context, name string, n int) ([]agents.VersionRow, error) {
	rows, err := a.q.Query(ctx, `SELECT av.version, ac.name, to_char(av.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'), av.note FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id JOIN ao.actors ac ON ac.id=av.created_by WHERE a.name=$1 ORDER BY av.version DESC LIMIT $2`, name, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, versionRow)
}

func versionRow(row pgx.CollectableRow) (v agents.VersionRow, err error) {
	err = row.Scan(&v.Version, &v.Who, &v.At, &v.Note)
	return
}

func (a agentRepo) ProviderByName(ctx context.Context, name string) (agents.Provider, bool, error) {
	return a.provider(ctx, `WHERE name=$1 AND removed_at IS NULL`, name)
}

func (a agentRepo) ProviderByID(ctx context.Context, id int64) (agents.Provider, bool, error) {
	return a.provider(ctx, `WHERE id=$1`, id)
}

func (a agentRepo) provider(ctx context.Context, where string, arg any) (p agents.Provider, ok bool, err error) {
	err = a.q.QueryRow(ctx, `SELECT id, name, auth, enabled FROM ao.providers `+where, arg).Scan(&p.ID, &p.Name, &p.Auth, &p.Enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

func (a agentRepo) EnabledProviders(ctx context.Context) ([]agents.Provider, error) {
	rows, err := a.q.Query(ctx, `SELECT id, name, auth, enabled FROM ao.providers WHERE enabled AND removed_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (p agents.Provider, err error) {
		err = row.Scan(&p.ID, &p.Name, &p.Auth, &p.Enabled)
		return
	})
}

func (a agentRepo) ChatEnv(ctx context.Context) (string, error) {
	name, err := environmentRepo{q: a.q}.OfSystem(ctx)
	var refused *contract.Refusal
	if errors.As(err, &refused) {
		return "", nil
	}
	return name, err
}

func (a agentRepo) EnabledModels(ctx context.Context, provider string) ([]string, error) {
	rows, err := a.q.Query(ctx, `SELECT pm.model FROM ao.provider_models pm JOIN ao.providers p ON p.id=pm.provider_id WHERE p.name=$1 AND p.removed_at IS NULL AND pm.removed_at IS NULL AND pm.enabled ORDER BY pm.model`, provider)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (a agentRepo) ModelOwners(ctx context.Context, model string) (string, error) {
	var out string
	err := a.q.QueryRow(ctx, `SELECT coalesce(string_agg(p.name, ', '), '') FROM ao.provider_models pm JOIN ao.providers p ON p.id=pm.provider_id WHERE pm.model=$1 AND p.removed_at IS NULL AND pm.removed_at IS NULL`, model).Scan(&out)
	return out, err
}

func (a agentRepo) Harness(ctx context.Context, name string) (*agents.Harness, error) {
	var manifest []byte
	var h agents.Harness
	err := a.q.QueryRow(ctx, `SELECT manifest, contract_ok_at IS NOT NULL FROM ao.harness_versions WHERE name=$1 AND is_current`, name).Scan(&manifest, &h.Proven)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.Auth = harnessAuth(manifest)
	return &h, nil
}

// harnessAuth is the sign-in kinds a manifest lists; one that cannot be read lists none.
func harnessAuth(manifest []byte) []string {
	var m struct {
		Auth []string `json:"auth"`
	}
	if json.Unmarshal(manifest, &m) != nil {
		return nil
	}
	return m.Auth
}

func (a agentRepo) ProvenHarnesses(ctx context.Context, provider string) ([]agents.HarnessOpt, error) {
	rows, err := a.q.Query(ctx, `SELECT h.name, h.version, h.manifest, pr.auth
		FROM ao.harness_versions h LEFT JOIN ao.providers pr ON pr.name=$1 AND pr.removed_at IS NULL WHERE h.is_current AND h.contract_ok_at IS NOT NULL ORDER BY h.name`, provider)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (x agents.HarnessOpt, err error) {
		var manifest []byte
		var auth *string // nil: no such provider, so no harness works with it
		err = row.Scan(&x.Name, &x.Version, &manifest, &auth)
		if auth != nil {
			kinds := harnessAuth(manifest)
			x.Works, x.Named = integrations.Accepts(kinds, *auth), slices.Contains(kinds, *auth)
		}
		return
	})
}

type instructionRepo repos

// instructionLock is the advisory lock that serialises writers of the next instruction version number.
const instructionLock = 727010

func (i instructionRepo) Lock(ctx context.Context) error {
	w, err := repos(i).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, instructionLock)
	return err
}

func (i instructionRepo) Latest(ctx context.Context, project *int64) (text string, version int, err error) {
	err = i.q.QueryRow(ctx, `SELECT body_md, version FROM ao.instruction_versions WHERE project_id IS NOT DISTINCT FROM $1 ORDER BY version DESC LIMIT 1`, project).Scan(&text, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, nil
	}
	return
}

func (i instructionRepo) Add(ctx context.Context, project *int64, version int, text, note string, by int64) error {
	w, err := repos(i).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `INSERT INTO ao.instruction_versions(project_id,version,body_md,sha,note,created_by) VALUES ($1,$2,$3,$4,$5,$6)`, project, version, text, hashOf(text), note, by)
	return err
}

func (i instructionRepo) Versions(ctx context.Context, project *int64, n int) ([]agents.VersionRow, error) {
	rows, err := i.q.Query(ctx, `SELECT iv.version, a.name, to_char(iv.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'), iv.note FROM ao.instruction_versions iv JOIN ao.actors a ON a.id=iv.created_by WHERE iv.project_id IS NOT DISTINCT FROM $1 ORDER BY iv.version DESC LIMIT $2`, project, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, versionRow)
}

func (i instructionRepo) Project(ctx context.Context, slug string) (int64, error) {
	var id int64
	err := i.q.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1 AND archived_at IS NULL`, slug).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, contract.Refuse(404, "There is no project %q.", slug)
	}
	return id, err
}

func hashOf(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
