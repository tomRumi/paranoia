// Package configexport writes the current state of AO's configuration as files (the config repository, LLD 2.3): one JSON file per entity, sorted keys, two-space indent,
// a final newline, so the same state always gives the same bytes. Entities refer to each other by name or slug; no row id, time, version number or author is written (git holds
// those). A secret is written as its name and vault path, never a value: a file that holds a credential (an address with a password or a token in it, a setting it does not know)
// stops the export, named, and the value is never printed. Card, run, user, session and evidence tables are not configuration and are never read. pkg/seed Import reads the files back.
// The export reads in one READ ONLY transaction, so it cannot write even when pointed at the live database.
// The owner's Settings page (web/screens/setup configio.go) offers the same files as one download (Pack) and, with a config repository set, commits them there (Commit).
// Next (not built yet): store.ConfigSaved, the hook every GUI save calls, runs Export after commit and commits the files to owner-config.
package configexport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/domain/config"
)

// DB is what Export needs: a pool or a connection.
type DB interface {
	BeginTx(ctx context.Context, opt pgx.TxOptions) (pgx.Tx, error)
}

// Runtime are the settings that are state of this box, not configuration: deputy_checks_since is when the checks were installed (pkg/deputy Since); a new box sets its own.
// config_repo is the path of this box's working copy of the config repository (the Settings page's export commits there): another box has its own.
var Runtime = []string{"deputy_checks_since", "config_repo"}

// Retired are settings no build reads any more. A box may still hold their rows and an older export their values: both are left out, neither is refused.
var Retired = []string{"source_project"}

// Install are the product's own MCP servers, which the installer writes on each box with that box's addresses: seed/system.json's (playwright, deputy_tools) and the memory servers
// (pkg/provision Mounts, at AO_MEMORY_URL). They are install state, not configuration, so two boxes export the same files (R29 a); the import links to the new box's own. Held to
// those two sources by TestConfigBackendInstallServersAreTheProductsOwn.
var Install = []string{"playwright", "deputy_tools", "project_memory", "agent_memory", "shared_memory"}

// The files, one query each: the path's parts (a name or slug is one part, checked by part) and the document. Each reads the CURRENT state of its table (W5): the current
// version of a versioned entity, the row itself of an unversioned one.
var queries = []string{
	// settings: limits, the never list, paused, ntfy (ao.settings, unversioned)
	`SELECT ARRAY['settings.json'], coalesce(jsonb_object_agg(key, value ORDER BY key) FILTER (WHERE key <> ALL($1::text[])), '{}') FROM ao.settings`,
	// secret refs: name, vault path and field (the value is in the vault, never in the database). The memory tokens' refs (memory/<namespace>/<field>) are the install's: `ao memory seed`
	// and project creation write them on each box, under the box's vault mount (AO_BAO_MOUNT, pkg/provision refs).
	`SELECT ARRAY['secret-refs.json'], coalesce(jsonb_agg(jsonb_build_object('name',name,'path',bao_path,'field',bao_field,'connector_only',connector_only,'kind',kind,'label',label) ORDER BY name), '[]') FROM ao.secret_refs
		WHERE removed_at IS NULL AND session_chat IS NULL AND name NOT LIKE 'memory/%'`,
	// skill sources (migration 0729): the git sources, each with its credential by name (the value is in the vault). The local source is the migration's own row, so it is in the file only
	// when its switch "Every run gets all its skills" is on (migration 0748); a box with no git source and no switch writes no file (an export the binary before 0729 can still import).
	`SELECT ARRAY['skill-sources.json'], jsonb_agg(jsonb_build_object('name',s.name,'url',s.url,'ref',s.ref,'credential',c.name,'all_skills',s.all_skills) ORDER BY s.name) FROM ao.skill_sources s
		LEFT JOIN ao.secret_refs c ON c.id=s.credential_id WHERE s.removed_at IS NULL AND (s.kind='git' OR s.all_skills) HAVING count(*) > 0`,
	// code hosts (migration 0730): the address, the module's host_config as registered, the bot token and the webhook secret by name (the values are in the vault). What the last
	// host_check said (bot, scopes, the check) is this box's status, not configuration. A box with no host writes no file (an export the binary before 0730 can still import).
	`SELECT ARRAY['code-hosts', h.name || '.json'], jsonb_build_object('module',h.module,'web_url',h.web_url,'api_url',h.api_url,'bundled',h.bundled,'host_config',h.host_config,
		'token',t.name,'webhook_secret',w.name)
		FROM ao.code_hosts h LEFT JOIN ao.secret_refs t ON t.id=h.token_ref_id LEFT JOIN ao.secret_refs w ON w.id=h.webhook_ref_id WHERE h.removed_at IS NULL`,
	// the common rules (instruction_versions with no project): the current version
	`SELECT ARRAY['rules.json'], jsonb_build_object('text', body_md, 'seed', ` + bySeed("created_by", "") + `) FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1`,
	// providers and their models (provider_models, unversioned)
	`SELECT ARRAY['providers', p.name, 'provider.json'], jsonb_build_object('wire',p.wire,'base_url',p.base_url,'auth',p.auth,'secret',s.name,'note',p.note,'enabled',p.enabled,'module',p.module,'module_config',p.module_config,'egress_hosts',to_jsonb(p.egress_hosts))
		FROM ao.providers p LEFT JOIN ao.secret_refs s ON s.id=p.secret_ref_id WHERE p.removed_at IS NULL`,
	`SELECT ARRAY['providers', p.name, 'models.json'], coalesce((SELECT jsonb_agg(jsonb_build_object('model',m.model,'context_tokens',m.context_tokens,'max_output_tokens',m.max_output_tokens,'vision',m.vision,'enabled',m.enabled) ORDER BY m.model)
		FROM ao.provider_models m WHERE m.provider_id=p.id AND m.removed_at IS NULL), '[]') FROM ao.providers p WHERE p.removed_at IS NULL`,
	// agents and their current version
	`SELECT ARRAY['agents', a.name || '.json'], jsonb_build_object('role_summary',a.role_summary,'move_role',a.move_role,'session_mode',a.session_mode,'archived',a.archived_at IS NOT NULL,
		'version',(SELECT jsonb_build_object('instructions',v.instructions_md,'provider',p.name,'model',v.model,'subagent_model',v.subagent_model,'effort',v.effort,'harness',v.harness_name,
			'default_env',e.name,'max_turns',v.max_turns,'skills',to_jsonb(v.skills),'skill_write',v.skill_write,'permissions',v.permissions,'open_web',v.open_web,'accept_token_exposure',v.accept_token_exposure,'no_tool_servers',v.no_tool_servers,'browser',v.browser,
			'seed',` + bySeed("v.created_by", "") + `) || CASE WHEN v.model_family IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('model_family', v.model_family) END
			FROM ao.agent_versions v JOIN ao.providers p ON p.id=v.provider_id LEFT JOIN ao.envs e ON e.id=v.default_env_id WHERE v.id=a.current_version_id))
		FROM ao.agents a`,
	// MCP servers and the classes of their tools (mcp_servers, mcp_tools: unversioned): every row but the product's own install servers (Install), whoever wrote it. Since the seed
	// split (R3) the product seed holds no owner server, so a server the seed wrote on a box (written_by NULL or the system actor) can be the owner's (a project's target) and must
	// travel. "seed" marks such a row: the import writes it as the seed's again, so a later seed may still replace it as on the box it came from (pkg/mcpreg).
	`SELECT ARRAY['mcp', m.name || '.json'], jsonb_build_object('transport',m.transport,'url',m.url,'command',to_jsonb(m.command),'rw_secret',rw.name,'ro_secret',ro.name,'user_secret',us.name,
		'ro_strategy',m.ro_strategy,'require_tools',to_jsonb(m.require_tools),'auth_scheme',m.auth_scheme,'probe',to_jsonb(m.probe),'tools',to_jsonb(m.tools),'cred_path',m.cred_path,
		'cred_field',m.cred_field,'oauth_auth_url',m.oauth_auth_url,'oauth_scopes',m.oauth_scopes,'all_runs',m.all_runs,'keeps',m.keeps,'note',m.note,'agent',ag.name,'project',(SELECT slug FROM ao.projects WHERE id=m.project_id),'seed',(m.written_by IS NULL OR ` + bySeed("m.written_by", "") + `),
		'tool_classes',coalesce((SELECT jsonb_object_agg(t.name, jsonb_build_object('class',t.class,'description',t.description,'owner_class',t.owner_class)) FROM ao.mcp_tools t WHERE t.server_id=m.id), '{}'))
		|| CASE WHEN m.ssh_commands IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('ssh_commands', to_jsonb(m.ssh_commands)) END
		FROM ao.mcp_servers m LEFT JOIN ao.secret_refs rw ON rw.id=m.rw_secret_ref_id LEFT JOIN ao.secret_refs ro ON ro.id=m.ro_secret_ref_id
		LEFT JOIN ao.secret_refs us ON us.id=m.user_secret_ref_id LEFT JOIN ao.agents ag ON ag.id=m.agent_id WHERE m.removed_at IS NULL AND m.name <> ALL(` + textArray(Install) + `)`,
	// envs and their current version: servers, slot answers (a server's name, or "none") and secret files by name
	`SELECT ARRAY['envs', e.name || '.json'], jsonb_build_object('description',e.description,'kind',e.kind,'project',p.slug,
		'version',(SELECT jsonb_build_object('image_ref',v.image_ref,'image_digest',v.image_digest,'tools',v.tools,'egress',v.egress,'memory',v.memory,'cpus',v.cpus,'pids',v.pids,'shm',v.shm,
			'browser',v.browser,'allow_dangerous',v.allow_dangerous,'skills',to_jsonb(v.skills),'cache_folders',to_jsonb(v.cache_folders),'cache_command',v.cache_command,
			'slots',(SELECT coalesce(jsonb_object_agg(k, CASE WHEN jsonb_typeof(a)='number' THEN to_jsonb((SELECT name FROM ao.mcp_servers WHERE id=(a#>>'{}')::bigint)) ELSE a END), '{}')
				FROM jsonb_each(v.slots) AS s(k, a)),
			'mcp_servers',coalesce((SELECT jsonb_agg(m.name ORDER BY m.name) FROM ao.mcp_servers m WHERE m.id=ANY(v.mcp_server_ids)), '[]'),
			'secrets',coalesce((SELECT jsonb_agg((x - 'secret_ref_id') || jsonb_build_object('secret', s.name) ORDER BY n) FROM jsonb_array_elements(v.secrets) WITH ORDINALITY AS f(x, n)
				LEFT JOIN ao.secret_refs s ON s.id=(x->>'secret_ref_id')::bigint), '[]'))
			FROM ao.env_versions v WHERE v.id=e.current_version_id))
		FROM ao.envs e LEFT JOIN ao.projects p ON p.id=e.project_id`,
	// workflow templates: the current version's graph
	`SELECT ARRAY['workflows', w.slug || '.json'], jsonb_build_object('name',w.name,'graph',v.graph,'seed',` + bySeed("v.created_by", "v.note") + `) FROM ao.workflows w LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.kind='template'`,
	// projects: the row (connector_config, unversioned; goals is the current text, goals_versions its history; skills and slot answers are its env's), its own workflow, rules and image recipe. A project on a
	// code host also names the host and its repository (code_host, repo); one configured by hand has neither key, so its file is the one the binary before 0730 reads.
	`SELECT ARRAY['projects', p.slug, 'settings.json'], jsonb_build_object('prefix',p.prefix,'kind',p.kind,'description',p.description,'goals',p.goals,'connector',p.connector,
		'connector_config',p.connector_config,'active',p.active,'max_agents',p.max_agents,'review_rounds',p.review_rounds,'wip_limit',p.wip_limit,
		'archived',p.archived_at IS NOT NULL,'evidence',p.evidence)
		|| CASE WHEN p.shared_places='' THEN '{}'::jsonb ELSE jsonb_build_object('shared_places',p.shared_places) END
		|| CASE WHEN p.code_host_id IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('code_host',(SELECT name FROM ao.code_hosts WHERE id=p.code_host_id),'repo',p.repo) END
		FROM ao.projects p`,
	`SELECT ARRAY['projects', p.slug, 'workflow.json'], jsonb_build_object('name',w.name,'template',t.slug,'graph',v.graph,'seed',` + bySeed("v.created_by", "v.note") + `)
		FROM ao.projects p JOIN ao.workflows w ON w.project_id=p.id LEFT JOIN ao.workflow_versions v ON v.id=w.current_version_id
		LEFT JOIN ao.workflow_versions tv ON tv.id=(SELECT template_version_id FROM ao.workflow_versions s WHERE s.workflow_id=w.id AND s.template_version_id IS NOT NULL ORDER BY s.version DESC LIMIT 1)
		LEFT JOIN ao.workflows t ON t.id=tv.workflow_id`,
	`SELECT ARRAY['projects', p.slug, 'rules.json'], jsonb_build_object('text', i.body_md, 'seed', ` + bySeed("i.created_by", "") + `)
		FROM ao.projects p JOIN LATERAL (SELECT body_md, created_by FROM ao.instruction_versions WHERE project_id=p.id ORDER BY version DESC LIMIT 1) i ON true`,
	// the project's live targets (migration 0740), each with the name of its MCP server; a project with none has no file
	`SELECT ARRAY['projects', p.slug, 'targets.json'], jsonb_build_object('targets',(SELECT jsonb_agg(jsonb_build_object('name',t.name,'server',m.name,'may_change',t.may_change) ORDER BY t.name)
		FROM ao.project_targets t JOIN ao.mcp_servers m ON m.id=t.tool_server_id WHERE t.project_id=p.id AND t.removed_at IS NULL))
		FROM ao.projects p WHERE EXISTS (SELECT 1 FROM ao.project_targets t WHERE t.project_id=p.id AND t.removed_at IS NULL)`,
	`SELECT ARRAY['projects', p.slug, 'image.json'], jsonb_build_object('containerfile',i.containerfile,'build_hosts',to_jsonb(i.build_hosts),'bases',to_jsonb(i.bases))
		|| CASE WHEN i.stack IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('stack',i.stack,'stack_sha',i.stack_sha) END
		FROM ao.projects p JOIN LATERAL (SELECT * FROM ao.project_image_versions WHERE project_id=p.id ORDER BY version DESC LIMIT 1) i ON true`,
}

// bySeed is the SQL of "the seed wrote this version and it is still the seed's": by the system actor, and for a workflow with the note 'seed', the marks pkg/seed reads before it
// moves a version to the next release's text (role text, common rules, templates). The files carry it as "seed" (R29 b), so the import writes such a version as the seed's
// again and a later seed upgrades a restored box as it upgrades the box the files came from. A version a person saved is false.
func bySeed(by, note string) string {
	s := "coalesce(" + by + "=(SELECT id FROM ao.actors WHERE name='system' AND kind='system'), false)"
	if note != "" {
		s = "coalesce(" + note + "='seed' AND " + by + "=(SELECT id FROM ao.actors WHERE name='system' AND kind='system'), false)"
	}
	return s
}

// textArray is the SQL literal of a fixed list of names (Install), as bySeed is SQL of fixed words.
func textArray(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "'" + strings.ReplaceAll(n, "'", "''") + "'"
	}
	return "ARRAY[" + strings.Join(q, ",") + "]::text[]"
}

// Export reads the configuration and returns its files by path (slash-separated, relative to the repository root).
func Export(ctx context.Context, db DB) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := readOnly(ctx, db, func(tx pgx.Tx) error {
		for _, q := range queries {
			var args []any
			if strings.Contains(q, "$1") {
				args = append(args, slices.Concat(Runtime, Retired))
			}
			rows, err := tx.Query(ctx, q, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var parts []string
				var doc []byte
				if err := rows.Scan(&parts, &doc); err != nil {
					rows.Close()
					return err
				}
				p, err := join(parts)
				if err == nil && !Owned(p) {
					err = fmt.Errorf("%s is not a path of the config repository (add its shape to configexport.shapes)", p)
				}
				if err == nil {
					err = check(p, doc)
				}
				if err == nil {
					out[p], err = Canon(doc)
				}
				if err != nil {
					rows.Close()
					return err
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// readOnly runs fn in one READ ONLY, REPEATABLE READ transaction: one consistent picture of the configuration, and Postgres refuses any write inside it.
func readOnly(ctx context.Context, db DB, fn func(pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return fn(tx)
}

// join makes a path of its parts; a name that is not one plain path part (a slash, a leading dot, empty) is refused in words.
func join(parts []string) (string, error) {
	for _, p := range parts {
		if p == "" || p == ".json" || strings.HasPrefix(p, ".") || strings.ContainsAny(p, "/\\\x00") {
			return "", fmt.Errorf("the name %q cannot be a file name in the config repository (%s)", p, strings.Join(parts, " / "))
		}
	}
	return strings.Join(parts, "/"), nil
}

// Canon is the one form of a file: JSON with sorted keys, two-space indent, no HTML escaping, a final newline, numbers as written.
func Canon(doc []byte) ([]byte, error) {
	v, err := decode(doc)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func decode(doc []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(doc))
	d.UseNumber()
	var v any
	err := d.Decode(&v)
	return v, err
}

// KnownSettings are the keys of ao.settings that are configuration (base.json, the migrations, the Settings screens, the limits the code reads with a default, the values the
// installer writes once: ops/install.sh, R9). A setting holds any value, so a key the export does not know stops it: it may hold a token. Runtime keys are left out, not refused.
var KnownSettings = []string{"alert_look_hours", "allow_unattended_oauth", "backoff_minutes", "backup_keep_daily", "backup_keep_weekly", "backup_max_age_hours", "card_slow_factor", "ci_stale_hours", "deputy_after_research_agents",
	"deputy_after_research_environments", "deputy_after_research_integrations", "deputy_after_research_limits", "deputy_after_research_never_alone", "deputy_after_research_projects",
	"deputy_after_research_resume", "deputy_after_research_schedules", "deputy_after_research_setup", "deputy_after_research_toolservers", "deputy_after_research_updates",
	"deputy_after_research_workflows", "deputy_may_agents", "deputy_may_cards",
	"deputy_may_environments", "deputy_may_integrations", "deputy_may_limits", "deputy_may_never_alone", "deputy_may_projects", "deputy_may_resume", "deputy_may_schedules", "deputy_may_setup",
	"deputy_may_updates", "deputy_may_workflows", "disk_stop_pct", "egress_never_hosts", "expected_keys", "forgejo_url", "gate_reminder_minutes", "image_build_cpus", "image_build_disk_gib",
	"image_build_memory", "image_build_minutes", "image_build_pids", "max_agents_global", "never_alone", "new_project_env_slots", "no_progress_minutes", "notify_muted_causes", "ntfy_url", "paused",
	"research_idle_hours", "research_scratch_mb", "research_wait_minutes", "restore_point_max_age_minutes", "run_horizon_hours", "screen_backend", "screen_provider", "screen_threshold",
	"session_delete_days", "session_hours", "session_idle_hours", "skills_repo", "ssh_output_kib", "ssh_timeout_seconds"}

// The parameters of an address that carry a credential (?api_key=..., ?token=...): by name, or a name that holds one of the words.
var (
	secretParams = map[string]bool{"key": true, "apikey": true, "api_key": true, "auth": true, "sig": true, "signature": true, "pass": true, "pwd": true, "passwd": true}
	secretWords  = []string{"token", "secret", "password"}
)

// check refuses a file that holds a credential, naming the file, the field and the rule, never the value. A credential belongs in the vault, named by a secret ref; the export does
// not rewrite it (a silent rewrite exports an address that no longer works, and hides that a secret sits in the database). Rules: the password part of an address
// (https://user:pass@host); a user name alone in a web address (https://token@host; ssh://git@host is a user, not a credential); a parameter of an address named like a credential.
// Not caught: a credential inside free text (an instruction, a note).
func check(file string, doc []byte) error {
	v, err := decode(doc)
	if err != nil {
		return err
	}
	if m, ok := v.(map[string]any); ok && file == "settings.json" {
		for _, k := range sortedKeys(m) {
			if !contains(KnownSettings, k) && !contains(Retired, k) {
				return fmt.Errorf("REFUSED: settings.json: the setting %q is not one the export knows (configexport.KnownSettings), and its value may be a credential. Nothing was exported: "+
					"add the key to KnownSettings when it is configuration, or to Runtime when it is this box's state", k)
			}
		}
	}
	return walk(v, "", func(field, s string) error {
		if rule := credential(s); rule != "" {
			return fmt.Errorf("REFUSED: %s: the field %s holds a credential (%s). Nothing was exported: put the credential in the vault as a secret ref, and save the field without it", file, field, rule)
		}
		return nil
	})
}

// credential says the rule a string breaks, or "".
func credential(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if _, ok := u.User.Password(); ok {
		return "an address with a password in it"
	}
	if u.User != nil && u.User.Username() != "" && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "ws" || u.Scheme == "wss") {
		return "a web address with a user name, which is a token there"
	}
	for k, vs := range u.Query() {
		lk := strings.ToLower(k)
		secret := secretParams[lk]
		for _, w := range secretWords {
			secret = secret || strings.Contains(lk, w)
		}
		if secret && strings.Join(vs, "") != "" {
			return fmt.Sprintf("an address whose parameter %q is a credential", k)
		}
	}
	return ""
}

// walk calls fn with each string of v and its field (dotted keys, [i] for a list item; keys in order, so the finding named is always the same one).
func walk(v any, at string, fn func(field, s string) error) error {
	switch x := v.(type) {
	case string:
		return fn(at, x)
	case []any:
		for i := range x {
			if err := walk(x[i], fmt.Sprintf("%s[%d]", at, i), fn); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range sortedKeys(x) {
			f := k
			if at != "" {
				f = at + "." + k
			}
			if err := walk(x[k], f, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// The paths of the repository that the export owns: exactly the shapes it writes. Everything else in the directory (README, .git, a connector's code, a project's proof files)
// is not its business, and is neither read nor removed.
var (
	shapes = []string{"settings.json", "secret-refs.json", "skill-sources.json", "rules.json", "skills.json", "agents/*.json", "envs/*.json", "mcp/*.json", "workflows/*.json",
		"code-hosts/*.json", "providers/*/provider.json", "providers/*/models.json", "projects/*/settings.json", "projects/*/workflow.json", "projects/*/rules.json", "projects/*/targets.json", "projects/*/image.json"}
	topDirs = []string{"agents", "envs", "mcp", "code-hosts", "providers", "projects", "workflows"}
)

// Owned says whether rel (slash-separated) is a path the export writes and removes.
func Owned(rel string) bool {
	for _, s := range shapes {
		if ok, _ := path.Match(s, rel); ok {
			return true
		}
	}
	return false
}

// validPaths checks that every path of files is one the export owns, in words: Pack and Write refuse the same way, and Write before it removes or writes anything (Export checks each path as its query emits it).
func validPaths(files map[string][]byte) error {
	for _, rel := range sortedPaths(files) {
		if !Owned(rel) {
			return fmt.Errorf("%s is not a path of the config repository", rel)
		}
	}
	return nil
}

func sortedPaths(files map[string][]byte) []string {
	out := make([]string, 0, len(files))
	for rel := range files {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

// Write puts files into dir: each file written, and every owned file of dir that is not among them removed (then its directory, when empty). It returns how many it removed.
func Write(dir string, files map[string][]byte) (removed int, err error) {
	if err := validPaths(files); err != nil {
		return 0, err
	}
	have, err := Read(dir)
	if err != nil {
		return 0, err
	}
	for rel := range have {
		if _, keep := files[rel]; !keep {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
				return removed, err
			}
			removed++
		}
	}
	for rel, b := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return removed, err
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return removed, err
		}
	}
	for _, d := range topDirs { // directories left empty by a removal (deepest first)
		var dirs []string
		filepath.WalkDir(filepath.Join(dir, d), func(p string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				dirs = append(dirs, p)
			}
			return nil
		})
		sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
		for _, p := range dirs {
			os.Remove(p) // only an empty directory goes
		}
	}
	return removed, nil
}

// Read returns the owned files of dir by path (a directory that does not exist has none).
func Read(dir string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == dir {
				return filepath.SkipDir
			}
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			if rel != "." && strings.HasPrefix(e.Name(), ".") { // .git
				return filepath.SkipDir
			}
			return nil
		}
		if !Owned(rel) {
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = b
		return err
	})
	return out, err
}

// Files is the whole export, the one `ao config export` writes and the Settings page offers: Export, and skills.json when this box has a skills store (head non-nil: the commit
// its main is at), naming the repository SkillsRepo says.
func Files(ctx context.Context, db DB, skillsDir string, head func(context.Context) (string, error)) (map[string][]byte, error) {
	files, err := Export(ctx, db)
	if err != nil || head == nil {
		return files, err
	}
	c, err := head(ctx)
	var repo string
	if err == nil {
		repo, err = SkillsRepo(ctx, files, skillsDir)
	}
	if err == nil {
		files["skills.json"], err = Skills(repo, c)
	}
	return files, err
}

// SkillsRepo is the repository skills.json names: the setting skills_repo when it is set (the skills repository's origin, e.g. <forgejo>/<org>/skills.git, which a new box can clone),
// else this box's own directory, which no other box can (the restore then says so). The setting is read from the export's own settings.json (the same snapshot) by config.Get's
// rule, so a skills_repo that is not a string stops the export in words instead of naming the box's directory.
func SkillsRepo(ctx context.Context, files map[string][]byte, local string) (string, error) {
	r, err := config.Get(ctx, settingsFile(files), config.SkillsRepo)
	if err != nil {
		return "", err
	}
	if r = strings.TrimSpace(r); r != "" {
		return r, nil
	}
	return local, nil
}

// settingsFile is an export's settings.json as a config.Source.
type settingsFile map[string][]byte

func (f settingsFile) Lookup(_ context.Context, name string) ([]byte, bool, error) {
	b, ok := f["settings.json"]
	if !ok {
		return nil, false, nil
	}
	var st map[string]json.RawMessage
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, false, fmt.Errorf("settings.json: %w", err)
	}
	raw, ok := st[name]
	return raw, ok, nil
}

// Skills is the file that names the skills (they live in their own git repository): the repository and the commit its main branch is at. `ao config import` clones a repository
// address at that commit (cmd/ao restoreSkills); a directory of the exporting box it only names.
func Skills(repo, commit string) ([]byte, error) {
	b, _ := json.Marshal(map[string]string{"repo": repo, "commit": commit})
	return Canon(b)
}
