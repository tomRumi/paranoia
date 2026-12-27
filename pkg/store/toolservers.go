package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// toolServerRepo is ao.mcp_servers and ao.mcp_tools: the SQL that was pkg/mcpreg's (the page, `ao mcp add` and the memory seed all write through Save), plus stdio servers and the
// scope of migration 0727.
type toolServerRepo repos

// ReposOn is the repositories on q, writable: for a caller that already holds a transaction of its own (pkg/mcpreg for the seed and `ao mcp add`, inside
// broker.SaveMCPServer's transaction). A service uses UnitOfWork instead.
func ReposOn(q DBTX) integrations.Repos { return repos{q: q} }

const toolServerCols = `SELECT m.id, m.name, m.transport, coalesce(m.url,''), coalesce(m.command,'{}'), coalesce(m.project_id,0), coalesce(p.slug,''),
	coalesce(rw.name,''), m.auth_scheme, coalesce(us.name,''), coalesce(m.cred_path,''), coalesce(m.cred_field,''), coalesce(m.tools,'{}'), m.all_runs, m.keeps, m.note, m.oauth_auth_url, m.oauth_scopes, m.ssh_commands,
	coalesce(ag.name,''), (a.id IS NULL OR (a.name='system' AND a.kind='system')), CASE WHEN a.id IS NULL OR (a.name='system' AND a.kind='system') THEN 'seed' ELSE a.name END,
	m.last_check_at, coalesce(m.last_check_ok,false), coalesce(m.last_check_text,''), m.last_check_class, m.last_check_detail,
	coalesce((SELECT array_agg(t.name ORDER BY t.name) FROM ao.mcp_tools t WHERE t.server_id=m.id),'{}'),
	coalesce((SELECT array_agg(t.class ORDER BY t.name) FROM ao.mcp_tools t WHERE t.server_id=m.id),'{}')
	FROM ao.mcp_servers m LEFT JOIN ao.projects p ON p.id=m.project_id LEFT JOIN ao.secret_refs rw ON rw.id=m.rw_secret_ref_id LEFT JOIN ao.secret_refs us ON us.id=m.user_secret_ref_id
	LEFT JOIN ao.agents ag ON ag.id=m.agent_id LEFT JOIN ao.actors a ON a.id=m.written_by`

func scanToolServer(row pgx.Row) (integrations.ToolServer, error) {
	var s integrations.ToolServer
	var scheme, user, path, field string
	var at *time.Time
	var seen, classes []string
	if err := row.Scan(&s.ID, &s.Name, &s.Transport, &s.URL, &s.Command, &s.Scope.ProjectID, &s.Scope.Project, &s.Auth.Cred, &scheme, &user, &path, &field, &s.Tools,
		&s.AllRuns, &s.Keeps, &s.Note, &s.Auth.AuthURL, &s.Auth.Scopes, &s.Commands, &s.OwnerAgent, &s.Seeded, &s.By, &at, &s.LastCheck.OK, &s.LastCheck.Text, &s.LastCheck.Class, &s.LastCheck.Detail, &seen, &classes); err != nil {
		return s, err
	}
	if at != nil {
		s.LastCheck.At = *at
	}
	if s.URL == integrations.BuiltinSSHListed {
		s.URL = integrations.BuiltinSSH
	}
	switch {
	case s.Transport == integrations.TransportStdio:
		s.Auth = integrations.ToolAuth{Kind: integrations.SignInNone}
	case path != "":
		s.Auth = integrations.ToolAuth{Kind: integrations.SignInTemplate, Path: path, Field: field}
	case s.Auth.Cred != "" && scheme == "basic":
		s.Auth.Kind, s.Auth.User = integrations.SignInBasic, user
	case s.Auth.Cred != "" && (scheme == integrations.SignInOAuthRefresh || scheme == integrations.SignInSSHKey): // the scheme column holds these kinds by their own names
		s.Auth.Kind = scheme // (AuthURL and Scopes are already read into Auth)
	case s.Auth.Cred != "":
		s.Auth.Kind = integrations.SignInToken
	default:
		s.Auth = integrations.ToolAuth{Kind: integrations.SignInNone}
	}
	if len(seen) > 0 {
		s.Classes = map[string]string{}
		for i, t := range seen {
			s.Classes[t] = classes[i]
		}
	}
	return s, nil
}

func (t toolServerRepo) list(ctx context.Context, where string, args ...any) ([]integrations.ToolServer, error) {
	rows, err := t.q.Query(ctx, toolServerCols+` WHERE m.removed_at IS NULL`+where+` ORDER BY m.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.ToolServer
	for rows.Next() {
		s, err := scanToolServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, t.usedBy(ctx, out)
}

// usedBy fills each server's uses in one query: the current version of an environment that lists it, a project's slot that names it (not the slot target of a project that has targets: they answer it), a project's target it is reached by, and a run that is going with an older
// version that lists it or whose recorded plan grants it (a slot's server, a target's: runs.plan tools) (mcpreg.Remove's three holds). Old versions that no live run uses are history and hold nothing.
func (t toolServerRepo) usedBy(ctx context.Context, ss []integrations.ToolServer) error {
	if len(ss) == 0 {
		return nil
	}
	ids := make([]int64, len(ss))
	at := map[int64]int{}
	for i, s := range ss {
		ids[i], at[s.ID] = s.ID, i
	}
	rows, err := t.q.Query(ctx, `SELECT u.sid, u.kind, u.name, u.project, u.href FROM (
		SELECT m AS sid, 'environment' AS kind, e.name, coalesce(p.slug,'') AS project, CASE WHEN p.slug IS NULL THEN '/integrations/defaults/'||e.name ELSE '/projects/'||p.slug||'/container' END AS href
			FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id LEFT JOIN ao.projects p ON p.id=e.project_id, unnest(ev.mcp_server_ids) m WHERE m = ANY($1)
		UNION ALL SELECT a.server::bigint, 'slot', a.slot, a.slug, '/projects/'||a.slug||'/container#env-slots' FROM `+SlotAnswersSQL+` a WHERE a.server ~ '^[0-9]{1,18}$' AND a.server::bigint = ANY($1)
			AND NOT (a.slot='target' AND EXISTS (SELECT 1 FROM ao.project_targets x WHERE x.project_id=a.project_id AND x.removed_at IS NULL))
		UNION ALL SELECT x.tool_server_id, 'target', x.name, p.slug, '/projects/'||p.slug||'/targets' FROM ao.project_targets x JOIN ao.projects p ON p.id=x.project_id WHERE x.removed_at IS NULL AND x.tool_server_id = ANY($1)
		UNION ALL SELECT DISTINCT m, 'live_run', r.run_key, coalesce(p.slug,''), '/runs/'||r.id FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id LEFT JOIN ao.projects p ON p.id=r.project_id, unnest(ev.mcp_server_ids) m
			WHERE r.status IN ('starting','running') AND m = ANY($1)
		UNION ALL SELECT DISTINCT (j->>'id')::bigint, 'live_run', r.run_key, coalesce(p.slug,''), '/runs/'||r.id FROM ao.runs r LEFT JOIN ao.projects p ON p.id=r.project_id,
			jsonb_array_elements(CASE WHEN jsonb_typeof(r.plan->'tools')='array' THEN r.plan->'tools' ELSE '[]'::jsonb END) j
			WHERE r.status IN ('starting','running') AND j->>'id' ~ '^[0-9]{1,18}$' AND (j->>'id')::bigint = ANY($1)
	) u ORDER BY u.sid, u.kind, u.project, u.name`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind string
		var u integrations.Use
		if err := rows.Scan(&id, &kind, &u.Name, &u.Project, &u.Href); err != nil {
			return err
		}
		u.Kind = integrations.UseKind(kind)
		if slices.Contains(ss[at[id]].UsedBy, u) { // a run that lists the server and was granted it is one use
			continue
		}
		ss[at[id]].UsedBy = append(ss[at[id]].UsedBy, u)
	}
	return rows.Err()
}

// List is every server, by name.
func (t toolServerRepo) List(ctx context.Context) ([]integrations.ToolServer, error) {
	return t.list(ctx, "")
}

// Get is one server by name.
func (t toolServerRepo) Get(ctx context.Context, name string) (integrations.ToolServer, error) {
	ss, err := t.list(ctx, ` AND m.name=$1`, strings.TrimSpace(name))
	if err != nil {
		return integrations.ToolServer{}, err
	}
	if len(ss) == 0 {
		return integrations.ToolServer{}, contract.Refuse(404, "There is no tool server named %q.", name)
	}
	return ss[0], nil
}

// Choices is the picker of one project's environment.
func (t toolServerRepo) Choices(ctx context.Context, project string) (integrations.ToolPicker, error) {
	all, err := t.List(ctx)
	if err != nil {
		return integrations.ToolPicker{}, err
	}
	return integrations.PickerOf(all, project), nil
}

// Carriers is, for each environment's current version, whether its image carries the program of the server: its name is in env_versions.tools, the list an image build sets
// from the image's own label. It is pkg/domain/environment ImageCarries's rule in SQL (held to it by TestCarriersIsImageCarries).
func (t toolServerRepo) Carriers(ctx context.Context, name string) ([]integrations.Carrier, error) {
	rows, err := t.q.Query(ctx, `SELECT e.name, coalesce(p.slug,''), jsonb_typeof(ev.tools)='array' AND ev.tools ? $1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id
		LEFT JOIN ao.projects p ON p.id=e.project_id WHERE p.archived_at IS NULL AND e.kind <> 'retired' ORDER BY e.kind DESC, coalesce(p.slug, e.name)`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Carrier
	for rows.Next() {
		var c integrations.Carrier
		if err := rows.Scan(&c.Env, &c.Project, &c.Carries); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecordCheck keeps the last check's outcome.
func (t toolServerRepo) RecordCheck(ctx context.Context, name string, c integrations.Check) error {
	w, err := repos(t).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `UPDATE ao.mcp_servers SET last_check_at=$2, last_check_ok=$3, last_check_text=$4, last_check_class=$5, last_check_detail=$6 WHERE name=$1 AND removed_at IS NULL`, name, c.At, c.OK, c.Text, string(c.Class), c.Detail)
	return err
}

// Drop is the tombstone of the server (removed_at): an environment version that listed it still names it, and its tools' classes stay with the row.
func (t toolServerRepo) Drop(ctx context.Context, id int64) error {
	w, err := repos(t).writer()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `UPDATE ao.mcp_servers SET removed_at=now() WHERE id=$1 AND removed_at IS NULL`, id)
	return err
}

func (t toolServerRepo) ref(ctx context.Context, q DBTX, name string) (*int64, error) {
	if name == "" {
		return nil, nil
	}
	var id int64
	if err := q.QueryRow(ctx, `SELECT id FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL AND session_chat IS NULL`, name).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, contract.Refuse(422, "There is no credential named %q (see Integrations, Credentials).", name)
		}
		return nil, err
	}
	return &id, nil
}

// Save writes the server. An HTTP server: a new row, or the row of that name updated in the columns the write says (the read-only strategy, the required tools and the read-only
// secret are not said by the page, so they stay as the row has them; a templated credential and a read-only secret exclude each other, so saving a template clears it). A stdio
// server: its command, tools, note and scope. A person's save makes the row theirs; the seed's replaces only a row no person saved since (0102).
func (t toolServerRepo) Save(ctx context.Context, w integrations.ToolServerSave) (int64, bool, error) {
	q, err := repos(t).writer()
	if err != nil {
		return 0, false, err
	}
	s := w.Server
	s.Name, s.URL = strings.TrimSpace(s.Name), strings.TrimSpace(s.URL)
	if s.URL == integrations.BuiltinSSHListed {
		s.URL = integrations.BuiltinSSH
	}
	w.Server = s
	if err := w.Validate(); err != nil {
		return 0, false, err
	}
	if w.SetCommands && len(s.Commands) > 0 {
		if !s.Builtin() {
			return 0, false, contract.Refuse(422, "A list of allowed commands is for an SSH server alone.")
		}
		if err := integrations.CheckCommandList(s.Commands); err != nil {
			return 0, false, err
		}
	} else if !w.SetCommands && s.Transport == integrations.TransportHTTP && !s.Builtin() {
		var listed bool
		err := q.QueryRow(ctx, `SELECT ssh_commands IS NOT NULL FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, s.Name).Scan(&listed)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, false, err
		}
		if listed && !w.Person {
			return 0, false, nil
		}
		if listed {
			return 0, false, contract.Refuse(409, "The server %q is an SSH server that runs only a list of allowed commands; it does not become another kind of server by this save. Choose \"Any command\" on its page under Tool servers first.", s.Name)
		}
	}
	var strategy, require, tools any // nil: not said (a new row gets the default, an existing row keeps what it has); tools nil = all
	if w.ROStrategy != "" {
		strategy = w.ROStrategy
	}
	if w.RequireTools != nil {
		require = w.RequireTools
	}
	if len(s.Tools) > 0 {
		tools = s.Tools
	}
	var project *int64
	if !s.Scope.Global() {
		project = &s.Scope.ProjectID
	}
	var id int64
	if s.Transport == integrations.TransportStdio {
		id, err = t.saveStdio(ctx, q, w, strategy, require, tools, project)
	} else {
		id, err = t.saveHTTP(ctx, q, w, strategy, require, tools, project)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if !w.Person {
			return 0, false, nil // the row is a person's (or of the other kind), and the seed does not overwrite it
		}
		var other string
		q.QueryRow(ctx, `SELECT transport FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, s.Name).Scan(&other)
		if other == integrations.TransportStdio {
			return 0, false, contract.Refuse(409, "The server %q is started inside the run (stdio); it has no address. A server's kind does not change: add the HTTP server under another name.", s.Name)
		}
		return 0, false, contract.Refuse(409, "The server %q is an HTTP server; a server's kind does not change: add the one started inside the run under another name.", s.Name)
	}
	var rf contract.Refusal
	if errors.As(err, &rf) {
		return 0, false, err
	}
	if err != nil {
		return 0, false, fmt.Errorf("server %s: %w", s.Name, Words(err))
	}
	if err := t.classTools(ctx, q, id, w); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

func (t toolServerRepo) saveStdio(ctx context.Context, q DBTX, w integrations.ToolServerSave, strategy, require, tools any, project *int64) (id int64, err error) {
	s := w.Server
	err = q.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name, transport, command, ro_strategy, require_tools, tools, all_runs, keeps, note, written_by, project_id)
		VALUES ($1,'stdio',$2,coalesce($3::text,'gateway_allowlist'),coalesce($4::text[],'{}'),$5,false,$6,$7,$8,$9)
		ON CONFLICT (name) WHERE removed_at IS NULL DO UPDATE SET command=EXCLUDED.command, ro_strategy=coalesce($3::text, ao.mcp_servers.ro_strategy), require_tools=coalesce($4::text[], ao.mcp_servers.require_tools),
		  tools=EXCLUDED.tools, keeps=EXCLUDED.keeps, note=EXCLUDED.note, written_by=EXCLUDED.written_by, project_id=CASE WHEN $10 THEN ao.mcp_servers.project_id ELSE $9 END
		  WHERE ao.mcp_servers.transport='stdio' AND ($11 OR ao.mcp_servers.written_by IS NULL OR ao.mcp_servers.written_by=$8)
		RETURNING id`, s.Name, s.Command, strategy, require, tools, s.Keeps, s.Note, w.By, project, w.KeepScope, w.Person).Scan(&id)
	return id, err
}

func (t toolServerRepo) saveHTTP(ctx context.Context, q DBTX, w integrations.ToolServerSave, strategy, require, tools any, project *int64) (id int64, err error) {
	s := w.Server
	var rw, user *int64
	var path, field any
	switch s.Auth.Kind {
	case integrations.SignInTemplate:
		path, field = s.Auth.Path, s.Auth.Field
	case integrations.SignInToken, integrations.SignInBasic, integrations.SignInOAuthRefresh, integrations.SignInSSHKey:
		if rw, err = t.ref(ctx, q, s.Auth.Cred); err != nil {
			return 0, err
		}
	}
	if s.Auth.Kind == integrations.SignInBasic {
		if user, err = t.ref(ctx, q, s.Auth.User); err != nil {
			return 0, err
		}
	}
	var scheme any // nil: not said, a row keeps its scheme and user secret
	if !w.KeepScheme {
		scheme = "bearer"
		switch s.Auth.Kind {
		case integrations.SignInBasic:
			scheme = "basic"
		case integrations.SignInOAuthRefresh, integrations.SignInSSHKey:
			scheme = s.Auth.Kind
		}
	}
	url, commands := s.URL, []string(nil)
	if w.SetCommands && len(s.Commands) > 0 {
		url, commands = integrations.BuiltinSSHListed, s.Commands
	}
	err = q.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy, require_tools, tools, rw_secret_ref_id, cred_path, cred_field, all_runs, keeps, note, written_by, auth_scheme, user_secret_ref_id, project_id, oauth_auth_url, oauth_scopes, ssh_commands)
			VALUES ($1,'http',$2,coalesce($3::text,'gateway_allowlist'),coalesce($4::text[],'{}'),$5,$6,$7,$8,$9,$10,$11,$12,coalesce($14::text,'bearer'),$15,$16,$18,$19,$21)
			ON CONFLICT (name) WHERE removed_at IS NULL DO UPDATE SET url=CASE WHEN NOT $20::bool AND ao.mcp_servers.ssh_commands IS NOT NULL THEN ao.mcp_servers.url ELSE EXCLUDED.url END,
			  ssh_commands=CASE WHEN $20::bool THEN EXCLUDED.ssh_commands ELSE ao.mcp_servers.ssh_commands END, ro_strategy=coalesce($3::text, ao.mcp_servers.ro_strategy), require_tools=coalesce($4::text[], ao.mcp_servers.require_tools), tools=EXCLUDED.tools,
			  rw_secret_ref_id=EXCLUDED.rw_secret_ref_id, ro_secret_ref_id=CASE WHEN $7::text IS NOT NULL THEN NULL ELSE ao.mcp_servers.ro_secret_ref_id END, cred_path=EXCLUDED.cred_path, cred_field=EXCLUDED.cred_field, all_runs=EXCLUDED.all_runs, keeps=EXCLUDED.keeps, note=EXCLUDED.note, written_by=EXCLUDED.written_by,
			  auth_scheme=coalesce($14::text, ao.mcp_servers.auth_scheme), user_secret_ref_id=CASE WHEN $14::text IS NULL THEN ao.mcp_servers.user_secret_ref_id ELSE $15 END,
			  project_id=CASE WHEN $17 THEN ao.mcp_servers.project_id ELSE $16 END,
			  oauth_auth_url=CASE WHEN $14::text IS NULL THEN ao.mcp_servers.oauth_auth_url ELSE $18 END, oauth_scopes=CASE WHEN $14::text IS NULL THEN ao.mcp_servers.oauth_scopes ELSE $19 END
			  WHERE ao.mcp_servers.transport='http' AND ($13 OR ao.mcp_servers.written_by IS NULL OR ao.mcp_servers.written_by=$12)
			RETURNING id`, s.Name, url, strategy, require, tools, rw, path, field, s.AllRuns, s.Keeps, s.Note, w.By, w.Person, scheme, user, project, w.KeepScope, s.Auth.AuthURL, s.Auth.Scopes, w.SetCommands, commands).Scan(&id)
	return id, err
}

// classTools: ToolClass classes the listed tools; Classes sets a seen tool's class.
func (t toolServerRepo) classTools(ctx context.Context, q DBTX, id int64, w integrations.ToolServerSave) error {
	s := w.Server
	// ToolClass classes the listed tools (the seed's and `ao mcp add`'s way): a tool dropped from the list loses the read class the write gave it (a tool nobody classed starts as
	// write), so a read-only run cannot keep calling what is no longer marked. The page sends no ToolClass: its per-tool selects (Classes) are its only control.
	if len(s.Tools) > 0 && w.ToolClass != "" {
		readable := []string{}
		if w.ToolClass == "read" {
			readable = s.Tools
		}
		if _, err := q.Exec(ctx, `DELETE FROM ao.mcp_tools WHERE server_id=$1 AND class='read' AND NOT (name = ANY($2::text[]))`, id, readable); err != nil {
			return err
		}
		for _, tool := range s.Tools {
			if _, err := q.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id, name, class, owner_class) VALUES ($1,$2,$3,true) ON CONFLICT (server_id, name) DO UPDATE SET class=EXCLUDED.class, owner_class=true`, id, tool, w.ToolClass); err != nil {
				return err
			}
		}
	}
	for tool, c := range s.Classes { // after the list's own classing, so the class said for one tool is the one that stays; a name never seen is not this write's to invent
		if _, err := q.Exec(ctx, `UPDATE ao.mcp_tools SET class=$3, owner_class=true WHERE server_id=$1 AND name=$2`, id, tool, c); err != nil {
			return err
		}
	}
	return nil
}
