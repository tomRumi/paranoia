package seed

// Import loads an export of pkg/configexport (the config repository) into the database, by the seed's rule: it only adds. An entity that exists (by its name or slug) is
// left as it is, versions and all; a setting is filled only where nobody set it (a migration's default). It is for a fresh install, after `ao migrate` and before `ao seed`, and
// refuses a database that already holds agent or workflow versions when no import came first (the seed first would keep the seed's and drop the files'). Its own import again adds
// nothing. A version is written in the name of the actor config-import, so a later seed treats it as the owner's and never moves it; a version the files mark as the seed's own
// ("seed", R29 b) is written as the seed wrote it (the system actor, note 'seed'), so the next release's seed upgrades it as on the box the files came from. The files hold only
// every MCP server of the box it came from but the product's own install servers (configexport Install). One a person saved is written by config-import, so the seed leaves it
// (pkg/mcpreg); one the files mark as the seed's ("seed") is written as the seed's. The install's servers are not in the files: the seed's install phase (Install) makes them before the
// import, so what names one links; a reference to a server that is still not there is left out and said by name in the result.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

// ImportActor is the actor an import writes as.
const ImportActor = "config-import"

func sorted[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Import loads files (paths as configexport.Export returns them) in one transaction and says what it added. It is for a fresh install (`ao config import`), and refuses a database
// the seed or a person has filled already (run).
func Import(ctx context.Context, pool *pgxpool.Pool, files map[string][]byte) (string, error) {
	o, err := apply(ctx, pool, files, false, true)
	if err != nil {
		return "", err
	}
	return o.String(), nil
}

// Plan is what ImportOnto would do now, worked out in a transaction that is rolled back: nothing is written (but the ids the inserts drew from their sequences).
func Plan(ctx context.Context, pool *pgxpool.Pool, files map[string][]byte) (Outcome, error) {
	return apply(ctx, pool, files, true, false)
}

// ImportOnto is Import on a box in use (the Settings page's import, after its Plan): the same rule, it only adds, but without the fresh-install refusal. That refusal guards
// against an import that silently keeps the seed's versions over the files'; the page shows the owner each thing that is there already and left as it is before they confirm.
func ImportOnto(ctx context.Context, pool *pgxpool.Pool, files map[string][]byte) (Outcome, error) {
	return apply(ctx, pool, files, true, true)
}

// apply runs the import in one transaction; onto drops the fresh-install refusal (ImportOnto), commit false rolls it back (Plan).
func apply(ctx context.Context, pool *pgxpool.Pool, files map[string][]byte, onto, commit bool) (Outcome, error) {
	c, err := configexport.Parse(files)
	if err != nil {
		return Outcome{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Outcome{}, err
	}
	defer tx.Rollback(ctx)
	im := &importer{ctx: ctx, tx: tx, c: c, onto: onto, newProject: map[string]int64{}, newAgent: map[string]int64{}}
	if err := im.run(); err != nil {
		return Outcome{}, err
	}
	if commit {
		if err := tx.Commit(ctx); err != nil {
			return Outcome{}, err
		}
	}
	return Outcome{Added: im.addedNames, Left: im.leftNames, Rows: im.added, LeftRows: im.left, ForSeed: im.forSeed, Retired: im.retired, ListDiffers: im.listDiffers}, nil
}

type importer struct {
	ctx         context.Context
	tx          pgx.Tx
	c           *configexport.Config
	listDiffers []string
	onto        bool // ImportOnto: a box in use, no fresh-install refusal
	by          int64
	sys         int64            // the seed's actor: the author of a version the files mark as the seed's
	newProject  map[string]int64 // slug -> id of a project this import made
	newAgent    map[string]int64
	srvScope    map[int64]string // server id -> the slug of the project it is the own server of, set once the projects exist (serverScopes)
	added       int
	left        int
	forSeed     []string // references to servers that are not in the files (the install's), left out
	retired     []Newer  // workflows written although they break a newer rule (Outcome.Retired)
	addedNames  []string // the entities added and left, by name (Outcome)
	leftNames   []string
}

// insert runs an INSERT ... ON CONFLICT DO NOTHING RETURNING id and says the new id, or 0 when the row existed; what names the entity in the Outcome ("" for a part of one).
func (im *importer) insert(what, sql string, args ...any) (int64, error) {
	var id int64
	err := im.tx.QueryRow(im.ctx, sql, args...).Scan(&id)
	if err == pgx.ErrNoRows {
		im.left++
		im.name(what, false)
		return 0, nil
	}
	if err == nil {
		im.added++
		im.name(what, true)
	}
	return id, err
}

func (im *importer) name(what string, added bool) {
	switch {
	case what == "":
	case added:
		im.addedNames = append(im.addedNames, what)
	default:
		im.leftNames = append(im.leftNames, what)
	}
}

// author is the actor and note a version is written with: the seed's own marks when the files say the seed wrote it, else config-import's.
func (im *importer) author(seed bool) (int64, string) {
	if seed {
		return im.sys, "seed"
	}
	return im.by, "config import"
}

func (im *importer) exec(sql string, args ...any) error {
	tag, err := im.tx.Exec(im.ctx, sql, args...)
	im.added += int(tag.RowsAffected())
	return err
}

// ref is the id of the row of table named name (nil for no name); a name that is not there is an error in words: the export refers to it, so it must be in the export.
// liveOnly is the condition that leaves out the tombstones (removed_at, migration 0739) of the tables that keep them.
func liveOnly(table string) string {
	switch table {
	case "secret_refs", "providers", "mcp_servers", "skill_sources", "code_hosts":
		return " AND removed_at IS NULL"
	}
	return ""
}

// removed is whether a person removed the object of that name: its row is a tombstone, and the seed does not write it again (Remove on its page is final).
func removed(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, table, name string) bool {
	var one int
	return q.QueryRow(ctx, `SELECT 1 FROM ao.`+table+` WHERE name=$1 AND removed_at IS NOT NULL LIMIT 1`, name).Scan(&one) == nil
}

func (im *importer) ref(table, col string, name *string) (*int64, error) {
	if name == nil {
		return nil, nil
	}
	var id int64
	if err := im.tx.QueryRow(im.ctx, `SELECT id FROM ao.`+table+` WHERE `+col+`=$1`+liveOnly(table), *name).Scan(&id); err != nil {
		return nil, fmt.Errorf("%s %q is named but not there: %w", table, *name, err)
	}
	return &id, nil
}

// server is the id of the MCP server name, which what names (a project's slot, an env); nil when it is not there: an install's server, which the files do not hold and the seed
// makes after the import. That reference is left out and said in the result.
func (im *importer) server(name, what string) (*int64, error) {
	var id int64
	err := im.tx.QueryRow(im.ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, name).Scan(&id)
	if err == pgx.ErrNoRows {
		im.forSeed = append(im.forSeed, what+" names "+name)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: mcp server %s: %w", what, name, err)
	}
	return &id, nil
}

func (im *importer) run() error {
	ctx, tx, c := im.ctx, im.tx, im.c
	if err := tx.QueryRow(ctx, sysActor).Scan(&im.sys); err != nil {
		return err
	}
	var again bool // an import came first: this one only adds what is still missing
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.actors WHERE name=$1 AND kind='system')`, ImportActor).Scan(&again); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `WITH i AS (INSERT INTO ao.actors(kind,name) VALUES ('system',$1) ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.actors WHERE name=$1 AND kind='system'))`, ImportActor).Scan(&im.by); err != nil {
		return fmt.Errorf("the actor %s: %w", ImportActor, err)
	}
	var foreign int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.agent_versions WHERE created_by<>$1) + (SELECT count(*) FROM ao.workflow_versions WHERE created_by<>$1)`, im.by).Scan(&foreign); err != nil {
		return err
	}
	if foreign > 0 && !again && !im.onto {
		return fmt.Errorf("REFUSED: this database already holds %d agent or workflow versions that no config import wrote (the seed's or a person's). The import only adds, so it would keep "+
			"those and leave out the versions of the files. Import into a fresh install: after `ao migrate` and before `ao seed`. Nothing was changed", foreign)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('ao.actor', $1, true)`, fmt.Sprint(im.by)); err != nil { // the goals trigger (migration 0010) writes in this name
		return err
	}
	for _, k := range sorted(c.Settings) {
		if slices.Contains(configexport.Retired, k) {
			continue
		}
		n := im.added
		if err := im.exec(`INSERT INTO ao.settings(key,value,updated_by) VALUES ($1,$2,$3) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by WHERE ao.settings.updated_by IS NULL`,
			k, []byte(c.Settings[k]), im.by); err != nil {
			return fmt.Errorf("setting %s: %w", k, err)
		}
		im.name(settingName(k, c.Settings[k], im.added > n), im.added > n)
	}
	for _, s := range c.Secrets {
		if removed(im.ctx, im.tx, "secret_refs", s.Name) {
			continue
		}
		if _, err := im.insert("secret ref "+s.Name, `INSERT INTO ao.secret_refs(name,bao_path,bao_field,connector_only,kind,label) VALUES ($1,$2,$3,$4,coalesce(nullif($5,''),'tool'),$6) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`, s.Name, s.Path, s.Field, s.ConnectorOnly, s.Kind, s.Label); err != nil {
			return fmt.Errorf("secret ref %s: %w", s.Name, err)
		}
	}
	for _, steps := range []func() error{im.skillSources, im.codeHosts, im.providers, im.agents, im.servers, im.templates, im.projects, im.targets, im.projectHosts, im.serverScopes, im.envs, im.agentVersions, im.rules} {
		if err := steps(); err != nil {
			return err
		}
	}
	return nil
}

// providerHosts holds an imported provider's egress hosts to the rule Add holds a module's to (design M3 §4.5, MUST 4): host names, no private address, at most 20, and none
// on the never list as this import leaves it (its settings are written first). A database with no never list yet (before `ao seed`) is held to the names alone: every run
// start reads the list again (launcher.CheckHosts, readiness), so a host it names later is still refused there, in words.
func (im *importer) providerHosts(name string, hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	if err := integrations.CheckEgressHosts(hosts); err != nil {
		return fmt.Errorf("REFUSED: provider %s: %v. Nothing was changed", name, err)
	}
	var have bool
	if err := im.tx.QueryRow(im.ctx, `SELECT EXISTS (SELECT 1 FROM ao.settings WHERE key='egress_never_hosts')`).Scan(&have); err != nil || !have {
		return err
	}
	never, err := ready.NeverHosts(im.ctx, im.tx)
	if err != nil {
		return fmt.Errorf("REFUSED: provider %s: %v. Nothing was changed", name, err)
	}
	for _, h := range hosts {
		if entry, hit := ready.NeverHit(h, never); hit {
			return fmt.Errorf("REFUSED: the provider %s of the files needs %s, which is on the never list (its entry %s; Settings → Limits). Remove it from the never list in the files, or leave the provider out. Nothing was changed", name, h, entry)
		}
	}
	return nil
}

func (im *importer) providers() error {
	for _, name := range sorted(im.c.Providers) {
		p := im.c.Providers[name]
		if removed(im.ctx, im.tx, "providers", name) {
			continue
		}
		sec, err := im.ref("secret_refs", "name", p.Secret)
		if err != nil {
			return fmt.Errorf("provider %s: %w", name, err)
		}
		if err := im.providerHosts(name, p.EgressHosts); err != nil {
			return err
		}
		if _, err := im.insert("provider "+name, `INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id,note,enabled,module,module_config,egress_hosts) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`,
			name, p.Wire, p.BaseURL, p.Auth, sec, p.Note, p.Enabled, p.Module, string(obj(p.ModuleConfig)), p.EgressHosts); err != nil {
			return fmt.Errorf("provider %s: %w", name, err)
		}
		for _, m := range im.c.Models[name] {
			if err := im.exec(`INSERT INTO ao.provider_models(provider_id,model,context_tokens,max_output_tokens,vision,enabled) SELECT id,$2,$3,$6,$4,$5 FROM ao.providers WHERE name=$1 AND removed_at IS NULL ON CONFLICT DO NOTHING`,
				name, m.Model, m.ContextTokens, m.Vision, m.Enabled, m.MaxOutputTokens); err != nil {
				return fmt.Errorf("provider %s model %s: %w", name, m.Model, err)
			}
		}
	}
	return nil
}

// agents makes the agents without their versions: a server may be owned by one, and a version names an env, which names servers.
func (im *importer) agents() error {
	for _, name := range sorted(im.c.Agents) {
		a := im.c.Agents[name]
		var aid int64
		if err := im.tx.QueryRow(im.ctx, `WITH i AS (INSERT INTO ao.actors(kind,name) VALUES ('agent',$1) ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.actors WHERE name=$1 AND kind='agent'))`, name).Scan(&aid); err != nil {
			return fmt.Errorf("agent %s: the name is taken by an actor that is not an agent: %w", name, err)
		}
		// a row with no version yet is the install phase's (the owner of an install server): the files fill it like a new one
		id, err := im.insert("agent "+name, `INSERT INTO ao.agents(id,name,role_summary,move_role,session_mode,archived_at) VALUES ($1,$2,$3,$4,$5,CASE WHEN $6 THEN now() END)
			ON CONFLICT (name) DO UPDATE SET role_summary=EXCLUDED.role_summary, move_role=EXCLUDED.move_role, session_mode=EXCLUDED.session_mode, archived_at=EXCLUDED.archived_at
			WHERE ao.agents.current_version_id IS NULL RETURNING id`,
			aid, name, a.RoleSummary, a.MoveRole, a.SessionMode, a.Archived)
		if err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		if id != 0 {
			im.newAgent[name] = id
		}
	}
	return nil
}

func (im *importer) servers() error {
	for _, name := range sorted(im.c.MCP) {
		s := im.c.MCP[name]
		if removed(im.ctx, im.tx, "mcp_servers", name) {
			continue
		}
		var ids [3]*int64
		for i, n := range []*string{s.RWSecret, s.ROSecret, s.UserSecret} {
			id, err := im.ref("secret_refs", "name", n)
			if err != nil {
				return fmt.Errorf("mcp server %s: %w", name, err)
			}
			ids[i] = id
		}
		ag, err := im.ref("agents", "name", s.Agent)
		if err != nil {
			return fmt.Errorf("mcp server %s: %w", name, err)
		}
		by, _ := im.author(s.Seed)
		id, err := im.insert("MCP server "+name, `INSERT INTO ao.mcp_servers(name,transport,url,command,rw_secret_ref_id,ro_secret_ref_id,user_secret_ref_id,ro_strategy,require_tools,auth_scheme,probe,tools,cred_path,cred_field,all_runs,keeps,note,agent_id,written_by,oauth_auth_url,oauth_scopes,ssh_commands)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`,
			name, s.Transport, s.URL, s.Command, ids[0], ids[1], ids[2], s.ROStrategy, nz(s.RequireTools), s.AuthScheme, nz(s.Probe), s.Tools, s.CredPath, s.CredField, s.AllRuns, s.Keeps, s.Note, ag, by, s.OAuthAuthURL, s.OAuthScopes, s.SSHCommands)
		if err != nil {
			return fmt.Errorf("mcp server %s: %w", name, err)
		}
		if id == 0 {
			if err := im.compareList(name, s.SSHCommands); err != nil {
				return fmt.Errorf("mcp server %s: %w", name, err)
			}
			continue
		}
		if s.Project != nil && *s.Project != "" {
			if im.srvScope == nil {
				im.srvScope = map[int64]string{}
			}
			im.srvScope[id] = *s.Project
		}
		for _, tool := range sorted(s.ToolClasses) {
			t := s.ToolClasses[tool]
			if err := im.exec(`INSERT INTO ao.mcp_tools(server_id,name,class,description,owner_class) VALUES ($1,$2,$3,$4,$5)`, id, tool, t.Class, t.Description, t.OwnerClass); err != nil {
				return fmt.Errorf("mcp server %s tool %s: %w", name, tool, err)
			}
		}
	}
	return nil
}

// compareList names an SSH server that stays as it is although the file holds another list of allowed commands for it.
func (im *importer) compareList(name string, file []string) error {
	var here []string
	if err := im.tx.QueryRow(im.ctx, `SELECT ssh_commands FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, name).Scan(&here); err != nil {
		return err
	}
	if !slices.Equal(here, file) {
		im.listDiffers = append(im.listDiffers, name+" (here "+commandCount(here)+", in the file "+commandCount(file)+")")
	}
	return nil
}

func commandCount(list []string) string {
	if list == nil {
		return "any command"
	}
	return fmt.Sprintf("a list of %d", len(list))
}

// serverScopes makes each server this import added the own server of the project its file names (mcp_servers.project_id, migration 0727): the servers are written
// before the projects, so the scope is set once they exist. A file naming a project that is neither here nor in the files is an error in words.
func (im *importer) serverScopes() error {
	for id, slug := range im.srvScope {
		tag, err := im.tx.Exec(im.ctx, `UPDATE ao.mcp_servers SET project_id=(SELECT id FROM ao.projects WHERE slug=$2) WHERE id=$1 AND EXISTS (SELECT 1 FROM ao.projects WHERE slug=$2)`, id, slug)
		if err != nil {
			return fmt.Errorf("mcp server %d: %w", id, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("an MCP server of the files is the own server of the project %s, which is not in the files", slug)
		}
	}
	return nil
}

// version writes version 1 of workflow wid from graph (none when graph is null), checked by the structural rules of design 4.2 as the seed checks its graphs, and makes it current.
func (im *importer) version(wid int64, what string, raw json.RawMessage, template *int64, seed bool) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	must, retired := graph.SplitRetired(graph.Check(g, graph.Catalog{}))
	if len(must) > 0 {
		var errs []string
		for _, f := range must {
			errs = append(errs, f.Text)
		}
		return fmt.Errorf("%s breaks the workflow rules: %v", what, errs)
	}
	if len(retired) > 0 {
		n := Newer{Workflow: what}
		for _, f := range retired {
			n.Rules = append(n.Rules, f.Text)
		}
		im.retired = append(im.retired, n)
	}
	by, note := im.author(seed)
	return im.exec(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by,template_version_id) VALUES ($1,1,$2,$3,$6,$4,$5) RETURNING id)
		UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=$1`, wid, []byte(raw), g.SHA256, by, template, note)
}

func (im *importer) templates() error {
	for _, slug := range sorted(im.c.Workflows) {
		w := im.c.Workflows[slug]
		id, err := im.insert("workflow template "+slug, `INSERT INTO ao.workflows(slug,name,kind) VALUES ($1,$2,'template') ON CONFLICT (slug) DO NOTHING RETURNING id`, slug, w.Name)
		if err == nil && id != 0 {
			err = im.version(id, "workflow "+slug, w.Graph, nil, w.Seed)
		}
		if err != nil {
			return fmt.Errorf("workflow %s: %w", slug, err)
		}
	}
	return nil
}

// projects makes each project that does not exist, with its own workflow, rules and image recipe. Its env comes with the envs (envs()), in the same transaction: the data checks at
// commit that a project has both (migrations 0704, 0705).
func (im *importer) projects() error {
	for _, slug := range sorted(im.c.Projects) {
		pf := im.c.Projects[slug]
		p := pf.Settings
		if pf.Workflow == nil {
			return fmt.Errorf("project %s has no workflow.json: a project runs its own workflow", slug)
		}
		// the row points at a template until its own workflow exists (projects_own_workflow is checked at commit); with no template named, at any template
		var tplSlug string
		if pf.Workflow.Template != nil {
			tplSlug = *pf.Workflow.Template
		}
		id, err := im.insert("project "+slug, `INSERT INTO ao.projects(slug,prefix,kind,description,goals,workflow_id,connector,connector_config,active,max_agents,review_rounds,wip_limit,archived_at,evidence,shared_places)
			VALUES ($1,$2,$3,$4,$5,(SELECT id FROM ao.workflows WHERE kind='template' ORDER BY slug=$6 DESC, slug LIMIT 1),$7,$8,$9,$10,$11,$12,CASE WHEN $13 THEN now() END,$14,$15)
			ON CONFLICT (slug) DO NOTHING RETURNING id`,
			slug, p.Prefix, p.Kind, p.Description, p.Goals, tplSlug, p.Connector, obj(p.ConnectorConfig), p.Active, p.MaxAgents, p.ReviewRounds, p.WipLimit, p.Archived, obj(p.Evidence), p.SharedPlaces)
		if err != nil {
			return fmt.Errorf("project %s: %w", slug, err)
		}
		if id == 0 {
			continue
		}
		im.newProject[slug] = id
		var wid int64
		if wid, err = im.insert("", `INSERT INTO ao.workflows(slug,name,kind,project_id) VALUES ($1,$2,'project',$3) RETURNING id`, store.ProjectWorkflowSlug(slug), pf.Workflow.Name, id); err != nil {
			return fmt.Errorf("project %s workflow: %w", slug, err)
		}
		var from *int64 // the copy came from the template's version that is current now (only current versions are exported)
		if pf.Workflow.Template != nil {
			var tv int64
			if err := im.tx.QueryRow(im.ctx, `SELECT current_version_id FROM ao.workflows WHERE slug=$1 AND kind='template' AND current_version_id IS NOT NULL`, tplSlug).Scan(&tv); err != nil {
				return fmt.Errorf("project %s: its workflow names the template %s, which has no version here: %w", slug, tplSlug, err)
			}
			from = &tv
		}
		if err := im.version(wid, "the workflow of "+slug, pf.Workflow.Graph, from, pf.Workflow.Seed); err != nil {
			return err
		}
		if _, err := im.tx.Exec(im.ctx, `UPDATE ao.projects SET workflow_id=$2 WHERE id=$1`, id, wid); err != nil {
			return err
		}
		if pf.Rules != nil {
			by, note := im.author(pf.Rules.Seed)
			if err := im.exec(`INSERT INTO ao.instruction_versions(project_id,version,body_md,sha,note,created_by) VALUES ($1,1,$2,$3,$5,$4)`, id, pf.Rules.Text, shaOf(pf.Rules.Text), by, note); err != nil {
				return fmt.Errorf("project %s rules: %w", slug, err)
			}
		}
		if i := pf.Image; i != nil {
			var stack, ssha *string
			if i.Stack != "" {
				stack, ssha = &i.Stack, &i.StackSHA
			}
			if err := im.exec(`INSERT INTO ao.project_image_versions(project_id,version,containerfile,build_hosts,bases,sha,note,created_by,stack,stack_sha) VALUES ($1,1,$2,$3,$4,$5,'config import',$6,$7,$8)`,
				id, i.Containerfile, nz(i.BuildHosts), nz(i.Bases), store.ImageRecipeSHA(i.Stack, i.StackSHA, i.Containerfile, i.BuildHosts, i.Bases), im.by, stack, ssha); err != nil {
				return fmt.Errorf("project %s image: %w", slug, err)
			}
		}
	}
	return nil
}

// targets makes the live targets of each project this import made, each reached by the server of that name (made by servers(), before). A server the files do not hold (an install's)
// leaves its target out, said in the result as any such reference.
func (im *importer) targets() error {
	for _, slug := range sorted(im.c.Projects) {
		pid, ok := im.newProject[slug]
		t := im.c.Projects[slug].Targets
		if !ok || t == nil {
			continue
		}
		for _, x := range t.Targets {
			sid, err := im.server(x.Server, "target "+x.Name+" of "+slug)
			if err != nil {
				return err
			}
			if sid == nil {
				continue
			}
			if err := im.exec(`INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id) VALUES ($1,$2,$3,$4)`, pid, x.Name, x.MayChange, *sid); err != nil {
				return fmt.Errorf("project %s target %s: %w", slug, x.Name, err)
			}
		}
	}
	return nil
}

// agentVersions gives each agent this import made its current version.
func (im *importer) agentVersions() error {
	for _, name := range sorted(im.newAgent) {
		v := im.c.Agents[name].Version
		if v == nil {
			continue
		}
		prov, err := im.ref("providers", "name", &v.Provider)
		if err == nil {
			var env *int64
			if env, err = im.ref("envs", "name", v.DefaultEnv); err == nil {
				by, note := im.author(v.Seed)
				err = im.exec(`WITH v AS (INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,subagent_model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,note,created_by,model_family)
					VALUES ($1,1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$16,$17,$18,$19,$15,$14,NULLIF($20,'')) RETURNING id)
					UPDATE ao.agents SET current_version_id=v.id FROM v WHERE ao.agents.id=$1`,
					im.newAgent[name], v.Instructions, shaOf(v.Instructions), *prov, v.Model, v.SubagentModel, v.Effort, v.Harness, env, v.MaxTurns, nz(v.Skills), v.SkillWrite, perms(v.Permissions), by, note, v.OpenWeb, v.AcceptTokenExposure, v.NoToolServers, v.Browser, v.ModelFamily)
			}
		}
		if err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		if i := slices.Index(im.addedNames, "agent "+name); i >= 0 { // the agent's entry says what importing it switches on
			im.addedNames[i] = fmt.Sprintf("agent %s: open_web = %v, accept_token_exposure = %v", name, v.OpenWeb, v.AcceptTokenExposure)
		}
	}
	return nil
}

// settingName is how the plan names a setting: a permission switch the import would write (deputy_may_*, deputy_after_research_*) with its value, so the owner sees what it switches on
// before confirming; any other setting, and one left as it is, by its key.
func settingName(key string, value json.RawMessage, added bool) string {
	if added && (strings.HasPrefix(key, "deputy_may_") || strings.HasPrefix(key, "deputy_after_research_")) {
		return "setting " + key + " = " + strings.TrimSpace(string(value))
	}
	return "setting " + key
}

// rules writes the common rules when there are none.
func (im *importer) rules() error {
	if im.c.Rules == nil {
		return nil
	}
	by, note := im.author(im.c.Rules.Seed)
	n := im.added
	err := im.exec(`INSERT INTO ao.instruction_versions(project_id,version,body_md,sha,note,created_by) SELECT NULL,1,$1,$2,$4,$3
		WHERE NOT EXISTS (SELECT 1 FROM ao.instruction_versions WHERE project_id IS NULL)`, im.c.Rules.Text, shaOf(im.c.Rules.Text), by, note)
	im.name("the common rules", im.added > n)
	return err
}

// obj and arr are a JSON value of the file, or the column's empty default when the file has none.
func obj(raw json.RawMessage) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return []byte("{}")
	}
	return raw
}

// perms is an agent version's permission matrix for the insert; a file without one gives NULL, which the NOT NULL column refuses for that agent.
func perms(raw json.RawMessage) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}

func arr(raw json.RawMessage) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return []byte("[]")
	}
	return raw
}
