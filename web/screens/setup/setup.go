// Package setup is the Setup area (backlog M3.3, design 14): one read-only page that lists every agent's instructions and Config, the providers, harnesses, environments, MCP servers, projects
// and connectors, and the editors for what the owner changes most: an agent's instructions and Config (provider, model, effort, harness, caps), the common rules, a project's instructions and
// settings (goals, slots, limits), and the Pause switch. An edit is a NEW version, never a change in place: a run that is already going keeps the version it started with, the next run uses
// the new one, and the two run pages show the two versions. Every save writes a history row.
package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	dagents "agent_orchestrator/pkg/domain/agents"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/provision"
	agsvc "agent_orchestrator/pkg/service/agents"
	svc "agent_orchestrator/pkg/service/integrations"
	prsvc "agent_orchestrator/pkg/service/projects"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Deps are what the screens need.
type Deps struct {
	Core *core.Server
	DB   *pgxpool.Pool
	// Catalog lists the connectors installed on the broker (the settings page picks among them); nil on an instance without a broker.
	Catalog wfbind.Catalog
	// Skills is the skills store the Skills screen edits; nil: the instance's own (skills.FromEnv), which is nil when it has none, and the screen says so.
	Skills *skills.Store
	// Credentials is the one picker query of credentials (pkg/service/integrations): the environment's secret files and the tool credentials of the MCP and connector boxes.
	// nil: the service on this database with no broker (the pickers need no vault).
	Credentials *svc.Credentials
	// ToolServers is the one picker of tool servers (pkg/service/integrations): the environment's ticks and the project's slots. nil: the service on this database (the pickers
	// need no broker).
	ToolServers *svc.ToolServers
	// CodeHosts is the project's code-host state (pkg/service/integrations): which host and repository the connector is built from, or the hand-made config and the host it
	// matches. nil: the service on this database with no broker (the box reads rows only; picks are on the Integrations screen).
	CodeHosts *svc.CodeHosts
	// Agents is the service behind an agent's instructions and Config and the common and project instructions (pkg/service/agents). nil: the service on this database.
	Agents *agsvc.Service
	// Projects is the service behind a project's Settings (pkg/service/projects). nil: the service on this database and Catalog.
	Projects *prsvc.Service
	// Settings is the service behind the instance settings pages (pkg/service/settings). nil: the service on this database.
	Settings *stsvc.Service
	// Memory finds and makes the memory tokens agents lack (pkg/provision); nil on an instance without a broker: the pages say nothing of them.
	Memory *provision.P
}

// S holds the screens.
type S struct {
	Deps
	tpl     *template.Template
	imports pendingImports // previewed config imports waiting for their confirm (configio.go)
}

// Register adds the routes of the Setup area to the shell's mux.
func Register(d Deps) *S {
	if d.Skills == nil {
		d.Skills = skills.FromEnv()
	}
	if d.Credentials == nil {
		d.Credentials = &svc.Credentials{UoW: store.UnitOfWork{DB: d.DB}}
	}
	if d.ToolServers == nil {
		d.ToolServers = &svc.ToolServers{UoW: store.UnitOfWork{DB: d.DB}}
	}
	if d.CodeHosts == nil {
		d.CodeHosts = &svc.CodeHosts{UoW: store.UnitOfWork{DB: d.DB}}
	}
	if d.Agents == nil {
		d.Agents = agentService(d.DB, d.Memory)
	}
	if d.Projects == nil {
		pb := wfbind.ProjectBinder{DB: d.DB, Catalog: d.Catalog}
		d.Projects = &prsvc.Service{UoW: pb.Unit(), Connectors: pb}
	}
	if d.Settings == nil {
		d.Settings = &stsvc.Service{UoW: store.SettingsUnit{DB: d.DB}, IsGitDir: isGitDir}
	}
	s := &S{Deps: d, tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.Live("setup", "/setup")
	d.Core.Live("settings", "/settings/limits")
	// Agents has its own list page and Create (agentlist.go). Defaults for new projects is the template environment's page (web/screens/environment).
	d.Core.Live("agents", "/agents")
	d.Core.Live("environments", "/integrations/defaults")
	m.HandleFunc("GET /setup", a(true, s.overview))
	m.HandleFunc("GET /agents", a(true, s.agentList))
	m.HandleFunc("GET /agents/new", a(true, s.agentNew))
	m.HandleFunc("POST /agents/new", a(false, s.agentCreate))
	m.HandleFunc("GET /agents/new/models", a(true, s.newModels))
	// the list of the local skills is the skill source local's page (Resources → Skills, design v3 M3 §2.4): the old address answers 308; a skill's editor stays here
	m.HandleFunc("GET /skills", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, svc.SkillSourceHref(domain.LocalSource), http.StatusPermanentRedirect)
	})
	m.HandleFunc("GET /skills/{name}", a(true, s.skillPage))
	m.HandleFunc("POST /skills/{name}", a(false, s.skillSave))
	m.HandleFunc("GET /agents/common", a(true, s.commonPage))
	m.HandleFunc("POST /agents/common", a(false, s.commonSave))
	m.HandleFunc("GET /agents/{name}/instructions", a(true, s.instrPage))
	m.HandleFunc("POST /agents/{name}/instructions", a(false, s.instrSave))
	m.HandleFunc("GET /agents/{name}/config", a(true, s.configPage))
	m.HandleFunc("POST /agents/{name}/config", a(false, s.configSave))
	m.HandleFunc("POST /agents/{name}/reach", a(false, s.reachSave))
	m.HandleFunc("POST /agents/{name}/memory", a(false, s.owner(s.memoryMake)))
	m.HandleFunc("GET /agents/{name}/config/models", a(true, s.configModels))
	m.HandleFunc("GET /projects/{slug}/instructions", a(true, s.projInstrPage))
	m.HandleFunc("POST /projects/{slug}/instructions", a(false, s.projInstrSave))
	m.HandleFunc("GET /projects/{slug}/settings", a(true, s.projSettingsPage))
	m.HandleFunc("POST /projects/{slug}/settings", a(false, s.projSettingsSave))
	m.HandleFunc("POST /projects/{slug}/tags/{id}", a(false, s.owner(s.tagSave)))
	// the MCP box moved to Resources → Tool servers (design v3 M3 §7.4): its three routes are 308s to the same action there; the slots are answered on the Environment form (web/screens/environment)
	m.HandleFunc("POST /projects/{slug}/mcp", a(false, s.mcpMoved("/integrations/tools")))
	m.HandleFunc("POST /projects/{slug}/mcp/check", a(false, s.mcpMoved("/integrations/tools/check")))
	m.HandleFunc("POST /projects/{slug}/mcp/remove", a(false, s.mcpMoved("/integrations/tools/remove")))
	// the models page moved to Resources → Models (design M3 §4.4): the old address answers 308 (a POST keeps its method and body)
	m.HandleFunc("/providers/{name}/models", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/integrations/providers/"+url.PathEscape(r.PathValue("name"))+"/models", http.StatusPermanentRedirect)
	})
	m.HandleFunc("GET /settings/limits", a(true, s.limitsPage))
	m.HandleFunc("POST /settings/limits", a(false, s.limitsSave))
	m.HandleFunc("POST /settings/build-limits", a(false, s.buildLimitsSave))
	m.HandleFunc("POST /settings/no-progress", a(false, s.noProgressSave))
	m.HandleFunc("POST /settings/limit", a(false, s.limitSave))
	m.HandleFunc("POST /settings/never-hosts", a(false, s.neverHostsSave))
	m.HandleFunc("GET /settings/config", a(true, s.cfgPage))
	m.HandleFunc("POST /settings/config/export", a(false, s.cfgExport))
	m.HandleFunc("POST /settings/config/repo", a(false, s.cfgRepoSave))
	m.HandleFunc("POST /settings/config/import", a(false, s.cfgImportPreview))
	m.HandleFunc("POST /settings/config/import/confirm", a(false, s.cfgImportConfirm))
	m.HandleFunc("GET /settings/deploy", a(true, s.deployPage))
	m.HandleFunc("POST /settings/deploy", a(false, s.deployRequest))
	return s
}

func (s *S) render(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}

// page writes a Setup page inside the shell.
func (s *S) page(w http.ResponseWriter, r *http.Request, u *core.User, status int, title string, crumbs []core.Crumb, tpl string, data map[string]any) {
	data["Title"], data["CanEdit"], data["Saved"] = title, u.CanDecide(), r.URL.Query().Get("saved")
	actions, _ := data["Actions"].(template.HTML)          // a page's own header actions (the list's primary button)
	if len(crumbs) == 0 || crumbs[0].Label != "Settings" { // Settings pages start at Settings, as the menu entry does; the others start at the sidebar item they are under
		if root := pageRoot(r.URL.Path); len(crumbs) == 0 {
			crumbs = []core.Crumb{{Label: root.Label}} // the page is the root itself
		} else {
			crumbs = append([]core.Crumb{root}, crumbs...)
		}
	}
	s.Core.Render(w, r, u, status, core.Page{Title: title, Crumbs: crumbs, Actions: actions, Body: s.render(tpl, data)})
}

func sha(b string) string { h := sha256.Sum256([]byte(b)); return hex.EncodeToString(h[:]) }

type editor func(w http.ResponseWriter, r *http.Request, u *core.User)

// owner wraps a save: only the owner role may change what runs (design 12). Anyone else gets words, nothing is written.
func (s *S) owner(next func(w http.ResponseWriter, r *http.Request, u *core.User)) editor {
	return func(w http.ResponseWriter, r *http.Request, u *core.User) {
		if !u.CanDecide() {
			http.Error(w, "Only the owner can change the setup.", http.StatusForbidden)
			return
		}
		r.ParseForm()
		next(w, r, u)
	}
}

func (s *S) overview(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	type agentRow struct {
		Name, Role, Provider, Model, Effort, Harness, Skills string
		Version, MaxTurns                                    int
		Mode                                                 string
	}
	var agents []agentRow
	rows, err := s.DB.Query(ctx, `SELECT a.name, a.role_summary, pr.name, av.model, av.effort, av.harness_name, av.version, coalesce(av.max_turns,0), array_to_string(av.skills,', '), a.session_mode, coalesce(av.model_family,''), `+store.OfferedModelsSQL+`
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.archived_at IS NULL ORDER BY a.name`)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	for rows.Next() {
		var x agentRow
		var family string
		var offered []string
		rows.Scan(&x.Name, &x.Role, &x.Provider, &x.Model, &x.Effort, &x.Harness, &x.Version, &x.MaxTurns, &x.Skills, &x.Mode, &family, &offered)
		x.Model = dagents.ModelLabel(x.Model, family, offered)
		agents = append(agents, x)
	}
	rows.Close()
	type provRow struct {
		Name, Wire, URL, Auth, Secret, Models string
		Enabled                               bool
	}
	var provs []provRow
	rows, _ = s.DB.Query(ctx, `SELECT p.name, p.wire, p.base_url, p.auth, coalesce(sr.name,'none'), coalesce((SELECT string_agg(model, ', ' ORDER BY model) FROM ao.provider_models pm WHERE pm.provider_id=p.id AND pm.enabled),''), p.enabled
		FROM ao.providers p LEFT JOIN ao.secret_refs sr ON sr.id=p.secret_ref_id WHERE p.removed_at IS NULL ORDER BY p.name`)
	for rows.Next() {
		var x provRow
		rows.Scan(&x.Name, &x.Wire, &x.URL, &x.Auth, &x.Secret, &x.Models, &x.Enabled)
		provs = append(provs, x)
	}
	rows.Close()
	type envRow struct {
		Name, Version, Image, Egress, Href string
		Dangerous                          bool
	}
	var envs []envRow
	rows, _ = s.DB.Query(ctx, `SELECT e.name, ev.version::text, ev.image_ref, coalesce((SELECT string_agg(x->>'host'||' ('||coalesce(nullif(x->>'allowed_in',''),'both')||')', ', ') FROM jsonb_array_elements(ev.egress) x),''), ev.allow_dangerous, CASE WHEN e.kind='template' THEN '/integrations/defaults' ELSE '/integrations/defaults/'||e.name END FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id LEFT JOIN ao.projects p ON p.id=e.project_id WHERE e.kind='template' OR p.kind='system' ORDER BY e.kind, e.name`)
	for rows.Next() {
		var x envRow
		rows.Scan(&x.Name, &x.Version, &x.Image, &x.Egress, &x.Dangerous, &x.Href)
		envs = append(envs, x)
	}
	rows.Close()
	type mcpRow struct{ Name, Transport, Where, Check, Href string }
	var mcps []mcpRow
	servers, _ := s.ToolServers.List(ctx)
	for _, x := range servers {
		check := "not checked"
		if !x.LastCheck.At.IsZero() {
			check = map[bool]string{true: "ok", false: "failing: " + x.LastCheck.Text}[x.LastCheck.OK]
		}
		mcps = append(mcps, mcpRow{Name: x.Name, Transport: x.Transport, Where: x.Address(), Check: check, Href: svc.ToolServerHref(x.Name)})
	}
	type projRow struct {
		Slug, Workflow, Goals, Connector string
		Active                           bool
	}
	var projs []projRow
	rows, _ = s.DB.Query(ctx, `SELECT p.slug, w.slug, left(p.goals,120), coalesce(p.connector,''), p.active FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE `+store.ListedProjectSQL+` ORDER BY p.slug`)
	for rows.Next() {
		var x projRow
		rows.Scan(&x.Slug, &x.Workflow, &x.Goals, &x.Connector, &x.Active)
		projs = append(projs, x)
	}
	rows.Close()
	var paused bool
	s.DB.QueryRow(ctx, `SELECT coalesce((SELECT value::text='true' FROM ao.settings WHERE key='paused'),false)`).Scan(&paused)
	s.page(w, r, u, 200, pageRoot(r.URL.Path).Label, nil, "setup_overview", map[string]any{"Agents": agents, "Providers": provs, "Harnesses": s.harnesses(ctx), "Envs": envs, "MCP": mcps, "Projects": projs, "Paused": paused})
}

// after redirects to the page with a saved note, or shows the page again with the refusal in words.
func (s *S) after(w http.ResponseWriter, r *http.Request, u *core.User, err error, version int, to string, show func(http.ResponseWriter, *http.Request, *core.User, int, string, string)) {
	if err == nil {
		http.Redirect(w, r, to+"?saved="+strconv.Itoa(version), http.StatusSeeOther)
		return
	}
	code, text := 500, err.Error()
	if rf, ok := err.(contract.Refusal); ok {
		code, text = rf.Code, rf.Text
	} else if in, ok := store.Words(err).(store.ErrInput); ok { // a rule the data keeps (migration 0705), in its own words
		code, text = 422, string(in)
	}
	show(w, r, u, code, text, "")
}

type versionRow struct {
	Version int
	Who, At string
	Note    string
}

type opt struct {
	Value, Label string
	On           bool
}

// harRow is one row of the harness box. A harness's proof (migration 0724, v3 M3 §4.6): proven by a release's CI on exactly this tree, or a proof of other bytes, which proves nothing
// and is said with both hashes (Expect: the hash the proof is of, when it is not this tree's).
type harRow struct {
	Name, Version, Tree, Auth     string
	Current, Proven               bool
	ProofRelease, ProofAt, Expect string
}

func (s *S) harnesses(ctx context.Context) []harRow {
	var hars []harRow
	rows, err := s.DB.Query(ctx, `SELECT name, version, left(tree_sha256,12), coalesce(manifest->>'auth',''), is_current, contract_ok_at IS NOT NULL,
		coalesce(proof->>'release',''), coalesce(left(proof->>'ran_at',10),''), CASE WHEN proof->>'tree_sha256' IS DISTINCT FROM tree_sha256 THEN coalesce(left(proof->>'tree_sha256',12),'') ELSE '' END
		FROM ao.harness_versions ORDER BY name, id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var x harRow
		if rows.Scan(&x.Name, &x.Version, &x.Tree, &x.Auth, &x.Current, &x.Proven, &x.ProofRelease, &x.ProofAt, &x.Expect) == nil {
			hars = append(hars, x)
		}
	}
	return hars
}

// pageRoot is the sidebar item a Setup page is under, so the title, the breadcrumb and the highlighted item say one name: Agents for /agents and an agent's pages,
// Projects for a project's settings and instructions, Setup for the rest.
func pageRoot(path string) core.Crumb {
	for _, r := range []core.Crumb{{Label: "Agents", Href: "/agents"}, {Label: "Projects", Href: "/projects"}} {
		if path == r.Href || strings.HasPrefix(path, r.Href+"/") {
			return r
		}
	}
	return core.Crumb{Label: "Setup", Href: "/setup"}
}

// agentService is the agents' service of an instance that was not handed one.
func agentService(db *pgxpool.Pool, mem *provision.P) *agsvc.Service {
	s := &agsvc.Service{UoW: store.AgentUnit{DB: db}}
	if mem != nil { // a nil *P in the interface field would not read as none
		s.Memory = mem
	}
	return s
}
