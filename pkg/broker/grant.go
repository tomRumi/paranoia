// Package broker is the one process that holds the secrets (design 2.3). It listens on one Unix socket per live run, serves the MCP gateway, the factory tools and
// /ready, and an admin socket for the app. A run's identity is its socket; its rights are its grant, a row of the runs table that lasts as long as the run is live.
package broker

import (
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/store"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/ready"
)

// errRefused marks a grant that cannot be built because what the run names is not allowed (a secret no run may have), as opposed to a database or vault that does not answer.
var errRefused = errors.New("not allowed")

// Querier is the part of a pgx pool or transaction the grant code needs.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// SecretRef names one vault field (a row of secret_refs): the mount and path, and the field.
type SecretRef struct {
	Name  string `json:"name"`
	Mount string `json:"mount"`
	Path  string `json:"path"`
	Field string `json:"field"`
	Kind  string `json:"kind,omitempty"` // the credential's class (secret_refs.kind): a broker login is used by the broker's own sign-ins only
}

// ServerGrant is one MCP server a run may reach.
type ServerGrant struct {
	Name           string     `json:"name"`
	URL            string     `json:"url"`
	AllowDangerous bool       `json:"allow_dangerous,omitempty"`
	Cred           *SecretRef `json:"cred,omitempty"`   // the credential the gateway uses for this run's mode (the agent never has it)
	Scheme         string     `json:"scheme,omitempty"` // how it is presented: bearer (the default) or basic
	User           *SecretRef `json:"user,omitempty"`   // basic: the user name (the Cred is the password)
	RequireTools   []string   `json:"require_tools,omitempty"`
	// Three facts of the server's row (migration 0101), the same for every server: Tools is the whole list the agent may see (nothing else is advertised or served; none = all), Keeps says
	// the back end keeps what it is sent where later runs read it, so a call that carries one of this run's secret values is refused before it leaves (D4), and Note is the one line
	// ready.md shows for the server. A memory mount is such a server with a templated credential; the project of its calls is hms's to resolve from the token, not the gateway's.
	Tools []string `json:"tools,omitempty"`
	Keeps bool     `json:"keeps,omitempty"`
	Note  string   `json:"note,omitempty"`
	// Target: the server is one of the run's targets (RunPlan.Targets), so a run that is read-only on it needs a tool of it classed read (ready.go noReadTool). ReadOnly: the run's access on
	// that target is ro, whatever its mode (the agents may not change the target): the server is granted with the read-only credential.
	Target   bool `json:"target,omitempty"`
	ReadOnly bool `json:"read_only,omitempty"`
	// ID is the server's row and Access says this run is a turn of a session about a project, where no call goes to it without the owner's Allow (session.go).
	ID     int64 `json:"id,omitempty"`
	Access bool  `json:"access,omitempty"`
	// Chat is the session (Access only), Logins the ones typed for it that the grant holds.
	Chat   int64        `json:"chat,omitempty"`
	Logins []*SecretRef `json:"logins,omitempty"`
}

// EffectiveMode is the mode the run has on this server: its own, or ro on a target the agents may only read. The gateway lists and serves the tools by it, and the credential is chosen by it.
func (s ServerGrant) EffectiveMode(runMode string) string {
	if s.ReadOnly {
		return "ro"
	}
	return runMode
}

// secrets are the vault entries that make up this server's credential: the secret (the token, or the password of Basic) and, for Basic, the user name, which is a secret of its own.
// Whatever redacts or hides "the credential" asks here, so a part cannot be left out by one site.
func (s ServerGrant) secrets() []*SecretRef {
	var refs []*SecretRef
	for _, r := range append([]*SecretRef{s.Cred, s.User}, s.Logins...) {
		if r != nil {
			refs = append(refs, r)
		}
	}
	return refs
}

// ProviderGrant is the model provider of the run. An API key or bearer key stays with the broker: the run is given a placeholder in EnvName and the broker's model route as its base URL,
// and the broker adds the key to each request (modelproxy.go). The subscription token (anthropic_oauth) is never swapped by a proxy: it reaches the run as environment (EnvName).
type ProviderGrant struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	Wire    string `json:"wire"`
	Auth    string `json:"auth"`
	Model   string `json:"model"`
	// SubagentModel is the model the Claude harness gives its subagents ("" = none); same provider, so the same key and host. Readiness proves it with the same 1-token call.
	SubagentModel string     `json:"subagent_model,omitempty"`
	Key           *SecretRef `json:"key,omitempty"`
	EnvName       string     `json:"env_name,omitempty"`
	// Proxied: the key stays with the broker (integrations.KeyViaBroker, decided once when the grant is built); the run is given a placeholder and contract.ModelRoute as its base URL.
	Proxied bool `json:"proxied,omitempty"`
}

// Grant is everything the broker allows one run.
type Grant struct {
	RunKey       string         `json:"run_key"`
	RunID        int64          `json:"run_id"`
	Mode         string         `json:"mode"` // ro, rw, brainstorm
	Project      string         `json:"project"`
	ProjectID    int64          `json:"project_id"`
	CardID       int64          `json:"card_id"`
	Agent        string         `json:"agent"`
	AgentID      int64          `json:"agent_id"`
	Servers      []ServerGrant  `json:"servers"`
	Perms        contract.Perms `json:"perms"`         // the agent version's permission matrix (the one source)
	FactoryTools []string       `json:"factory_tools"` // derived from Perms.Tools() when the grant is built, for the run page and the ready text; never read back as a source
	Provider     ProviderGrant  `json:"provider"`
	Files        []FileGrant    `json:"files,omitempty"` // tool credentials of the env, as files under /run/secrets (design 7: "Tool credential")
	// SessionChat is the chat session about a project this run is a turn of, 0 for every other run; LeftOut are the project's servers that could not be granted to it, each with why.
	SessionChat int64    `json:"session_chat,omitempty"`
	LeftOut     []string `json:"left_out,omitempty"`
	// Plan is what the grant was built from (environment.Compose on the run's own row): the opener records it on the run (runs.plan) with the grant, and the render and the run
	// page read it there. It is not part of the grant's JSON.
	Plan environment.RunPlan `json:"-"`
}

// FileGrant is one tool credential of the run's environment (env_versions.secrets): the secret, and the file name it has under /run/secrets. The value is read from the vault for each
// start and goes to the launcher only (runEnv); the grant names it.
type FileGrant struct {
	File string     `json:"file"`
	Ref  *SecretRef `json:"ref"`
}

// SecretsMount is where a run finds its tool credentials (ready.SecretsMount).
const SecretsMount = ready.SecretsMount

// ViaBroker says whether the provider's key stays with the broker.
func (p ProviderGrant) ViaBroker() bool { return p.Proxied && p.Key != nil && p.EnvName != "" }

// heldSecrets are the secrets whose values the run itself is handed (runEnv): the subscription token when the provider is one (an API or bearer key stays with the broker: ViaBroker), and the tool credentials of its env as files. Whatever hides the run's
// values from what it writes or says (the gateway's scrub, /redact) takes this list, so a value handed to a run is never left out of one of them.
func (g *Grant) heldSecrets() []*SecretRef {
	var refs []*SecretRef
	if g.HoldsToken() {
		refs = append(refs, g.Provider.Key)
	}
	for _, f := range g.Files {
		refs = append(refs, f.Ref)
	}
	return refs
}

// scrubSecrets are the values hidden from what the run writes or says: the secrets it holds (heldSecrets) and the provider key the broker holds for it (ViaBroker), which the run never has but
// which is a credential of its gateway all the same: a tool call that carries it, a transcript that shows it, is scrubbed. HoldsSecrets asks heldSecrets, not this.
func (g *Grant) scrubSecrets() []*SecretRef {
	refs := g.heldSecrets()
	if g.Provider.ViaBroker() {
		refs = append(refs, g.Provider.Key)
	}
	return refs
}

// HoldsSecrets says whether any secret value is put into the run's container: the subscription token as environment (an API or bearer key stays with the broker), or a tool credential as a file. A run that holds one must not have open
// egress, because the agent can read what is in its own container and send it anywhere (cmd/ao openEgress).
func (g *Grant) HoldsSecrets() bool { return len(g.heldSecrets()) > 0 }

// HoldsToken says whether the run's provider key is put into its container (the subscription token, which no proxy may swap), and HoldsCredentialFiles whether a tool credential is. The owner may
// accept the first for one agent (agent_versions.accept_token_exposure); the second is never accepted.
func (g *Grant) HoldsToken() bool {
	return g.Provider.Key != nil && g.Provider.EnvName != "" && !g.Provider.ViaBroker()
}

func (g *Grant) HoldsCredentialFiles() bool { return len(g.Files) > 0 }

// HasFactoryTool reports whether the run may call the named factory tool.
func (g *Grant) HasFactoryTool(n string) bool {
	for _, t := range g.FactoryTools {
		if t == n {
			return true
		}
	}
	return false
}

// Refusal names the matrix row that refuses a factory tool to this run's agent ("description is ro for tester"); "" when no row does.
func (g *Grant) Refusal(tool string) string {
	if tool == contract.RunCheckTool {
		return "run_check is for a run whose own look a gate or a tester's pass rests on; this run's step asks for none"
	}
	return g.Perms.Refusal(g.Agent, tool)
}

// Server returns the grant of one MCP server by name.
func (g *Grant) Server(n string) *ServerGrant {
	for i := range g.Servers {
		if g.Servers[i].Name == n {
			return &g.Servers[i]
		}
	}
	return nil
}

func splitPath(p string) (mount, path string, err error) {
	m, rest, ok := strings.Cut(p, "/")
	if !ok || m == "" || rest == "" {
		return "", "", fmt.Errorf("vault path %q is not <mount>/<path>", p)
	}
	return m, rest, nil
}

// BuildGrant reads what the run was started with and decides what it may do. The tools of an MCP server are NOT decided here: their classes can change while the run
// lives, and a new tool starts as `write` (mcp_tools), so the gateway reads the classes at the time of the call.
func BuildGrant(ctx context.Context, q Querier, runKey string) (Grant, error) {
	var g Grant
	var provID, avID int64
	var model string
	err := q.QueryRow(ctx, `SELECT r.id, r.run_key, r.mode, coalesce(p.slug,''), coalesce(r.project_id,0), coalesce(r.card_id,0), a.name, a.id, r.provider_id, r.model, r.agent_version_id
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id LEFT JOIN ao.projects p ON p.id=r.project_id WHERE r.run_key=$1`, runKey).
		Scan(&g.RunID, &g.RunKey, &g.Mode, &g.Project, &g.ProjectID, &g.CardID, &g.Agent, &g.AgentID, &provID, &model, &avID)
	if err != nil {
		return g, fmt.Errorf("grant for %s: %w", runKey, err)
	}
	var noTools bool
	if err := q.QueryRow(ctx, `SELECT permissions, no_tool_servers FROM ao.agent_versions WHERE id=$1`, avID).Scan(&g.Perms, &noTools); err != nil {
		return g, err
	}
	g.FactoryTools = g.Perms.Tools()
	if noTools { // an agent set to no tool servers (the researcher) only reads and answers: the factory server is a tool server too, so it gets no factory tool, not even submit_result.
		// Its one output is its final reply, which the research call reads (pkg/chat Runner.reply); a typed result would be free text the query role reads, and ux_ideas would be cards.
		g.Perms, g.FactoryTools = contract.Perms{}, nil
	}
	if g.CardID != 0 && !noTools {
		if err := addRunCheck(ctx, q, &g); err != nil {
			return g, err
		}
	}
	if g.Provider, err = providerGrant(ctx, q, provID, model, g.Project); err != nil {
		return g, err
	}
	if err := q.QueryRow(ctx, `SELECT coalesce(subagent_model,'') FROM ao.agent_versions WHERE id=$1`, avID).Scan(&g.Provider.SubagentModel); err != nil {
		return g, err
	}
	plan, err := ready.Plan(ctx, q, g.RunID)
	if err != nil {
		return g, err
	}
	g.Plan = plan
	if err := q.QueryRow(ctx, `SELECT coalesce((SELECT ch.id FROM ao.runs r JOIN ao.chats ch ON ch.id=r.chat_id WHERE r.id=$1 AND r.kind='chat' AND ch.project_id=r.project_id), 0)`, g.RunID).Scan(&g.SessionChat); err != nil {
		return g, err
	}
	if g.Servers, g.LeftOut, err = serverGrants(ctx, q, plan, g.Mode, g.Project, g.Agent); err != nil {
		return g, err
	}
	if g.SessionChat != 0 && !noTools {
		if err := addSessionLogins(ctx, q, &g); err != nil {
			return g, err
		}
		g.FactoryTools = append(g.FactoryTools, requestAccessTool)
	}
	if g.Files, err = fileGrants(ctx, q, plan, g.Project); err != nil {
		return g, err
	}
	return g, narrowWoken(ctx, q, &g)
}

// addRunCheck gives the run that must show its own look the tool that records one (evidence.WantsRunCheck, the rule the brief reads too). It is not a row of the agent's permissions: an agent saved
// before the tool existed has it as well.
func addRunCheck(ctx context.Context, q Querier, g *Grant) error {
	var role, kind string
	if err := q.QueryRow(ctx, `SELECT a.move_role, coalesce(p.evidence->>'kind','') FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id LEFT JOIN ao.projects p ON p.id=r.project_id WHERE r.id=$1`, g.RunID).Scan(&role, &kind); err != nil {
		return err
	}
	step, node, err := store.RunStep(ctx, q, g.RunID)
	if err != nil {
		return err
	}
	if evidence.WantsRunCheck(step, node, kind, role) {
		g.FactoryTools = append(g.FactoryTools, contract.RunCheckTool)
	}
	return nil
}

// memoryServers are the servers a run for alerts keeps beside its own tools (pkg/provision adds them).
var memoryServers = []string{"agent_memory", "shared_memory", "project_memory"}

// narrowWoken: a run the deputy-owner was woken for (its chat is bound to one project) reaches its own tools only, which hold it to that project: no other server, no credential file, no factory
// tool. A run that decides memory notes (its chat decides_notes) reaches less: decide_notes alone, and a memory curation run (curates_step) curate_note or submit_memory_pages alone, so what it reads in a note can move nothing else.
// A run started for open alerts (looks_at_alerts) reaches its own tools and its memory.
func narrowWoken(ctx context.Context, q Querier, g *Grant) error {
	var woken, decides, looks bool
	var curates string
	if err := q.QueryRow(ctx, `SELECT coalesce(bool_or(c.runs_project_id IS NOT NULL),false), coalesce(bool_or(c.decides_notes),false), coalesce(max(c.curates_step),''), coalesce(bool_or(c.looks_at_alerts),false) FROM ao.runs r JOIN ao.chats c ON c.id=r.chat_id WHERE r.id=$1`, g.RunID).
		Scan(&woken, &decides, &curates, &looks); err != nil || !(woken || decides || curates != "" || looks) {
		return err
	}
	only := map[string]string{"decide": contract.CurateNoteTool, "merge": contract.SubmitPagesTool}[curates]
	if decides {
		only = contract.DecideNotesTool
	}
	g.Servers = slices.DeleteFunc(g.Servers, func(s ServerGrant) bool {
		return s.Name != deputyToolsServer && !(looks && only == "" && slices.Contains(memoryServers, s.Name))
	})
	if only != "" {
		for i := range g.Servers {
			g.Servers[i].Tools = []string{only}
		}
	}
	g.Files, g.Perms, g.FactoryTools = nil, contract.Perms{}, nil
	return nil
}

func providerGrant(ctx context.Context, q Querier, id int64, model, project string) (ProviderGrant, error) {
	var pv ProviderGrant
	var ref *int64
	if err := q.QueryRow(ctx, `SELECT name, wire, base_url, auth, secret_ref_id FROM ao.providers WHERE id=$1`, id).Scan(&pv.Name, &pv.Wire, &pv.BaseURL, &pv.Auth, &ref); err != nil {
		return pv, err
	}
	pv.Model, pv.EnvName = model, integrations.EnvVarFor(integrations.AuthKind(pv.Auth)) // the one table of sign-in kind -> variable (pkg/domain/integrations)
	if ref != nil {
		var err error
		if pv.Key, err = RunSecretRef(ctx, q, *ref, project); err != nil {
			return pv, err
		}
		if pv.Key.Kind == string(integrations.ClassBroker) {
			return pv, fmt.Errorf("%w: the provider key is a Broker login, which only the broker uses and no run is given", errRefused)
		}
		pv.Proxied = integrations.KeyViaBroker(integrations.AuthKind(pv.Auth), true)
	}
	return pv, nil
}

// serverGrants lists the HTTP MCP servers of the run's plan with the credential for its mode (a stdio server is run by the harness inside the env: no gateway).
//
// A server whose credential is a template (cred_path, cred_field: memory, one token per project and agent) is given the secret_refs row the template names for this run; a run the template
// does not fit (it needs a project, the run has none) gets no such server, and a run whose row is missing is refused in words, not given a server it cannot use.
func serverGrants(ctx context.Context, q Querier, plan environment.RunPlan, mode, project, agent string) (out []ServerGrant, leftOut []string, err error) {
	access := map[int64]string{}
	for _, tg := range plan.Targets {
		access[tg.ID] = tg.Access
	}
	for _, t := range plan.Tools {
		if t.Kind != environment.KindHTTP {
			continue
		}
		a, isTarget := access[t.ID]
		m := mode
		if isTarget && a == environment.AccessRO && mode == "rw" { // a target the agents may only read is granted as an ro run would have it, in an rw step too
			m = "ro"
		}
		s, ok, err := serverGrant(ctx, q, t.ID, plan.AllowDangerous, m, project, agent)
		if err != nil && t.Access && errors.Is(err, errRefused) { // one broken server of the project does not stop the session
			leftOut = append(leftOut, t.Name+": "+strings.TrimPrefix(err.Error(), "not allowed: "))
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if ok {
			s.Target, s.ReadOnly = isTarget, isTarget && m == "ro" && mode != "ro"
			s.ID, s.Access = t.ID, t.Access
			out = append(out, s)
		}
	}
	return out, leftOut, nil
}

// serverGrant is one server of serverGrants: the row of an HTTP server with the credential for the mode. ok is false for a row that is not an HTTP server and for a templated credential that
// does not fit (no such server for this run). The owner's check of a server (CheckServer) builds its grant here too, so it presents what a run would.
func serverGrant(ctx context.Context, q Querier, id int64, allowDanger bool, mode, project, agent string) (s ServerGrant, ok bool, err error) {
	s.AllowDangerous = allowDanger
	var rw, ro, user *int64
	var strategy string
	var url, credPath, credField *string
	if err := q.QueryRow(ctx, `SELECT name, url, rw_secret_ref_id, ro_secret_ref_id, ro_strategy, require_tools, auth_scheme, user_secret_ref_id, tools, cred_path, cred_field, keeps, note FROM ao.mcp_servers WHERE id=$1 AND transport='http'`, id).
		Scan(&s.Name, &url, &rw, &ro, &strategy, &s.RequireTools, &s.Scheme, &user, &s.Tools, &credPath, &credField, &s.Keeps, &s.Note); err != nil {
		if err == pgx.ErrNoRows {
			return s, false, nil
		}
		return s, false, err
	}
	s.URL = *url
	if credPath != nil {
		ref, applies, err := ready.TemplatedRef(ctx, q, *credPath, *credField, project, agent)
		if err != nil {
			return s, false, err
		}
		if !applies {
			return s, false, nil
		}
		if ref == nil {
			return s, false, &ready.ProblemError{Problem: ready.MemoryProblem(s.Name, *credPath, project, agent)}
		}
		rw = ref
	}
	if use := ready.CredentialFor(mode, strategy, rw, ro); use != nil {
		var err error
		if s.Cred, err = RunSecretRef(ctx, q, *use, project); err != nil {
			return s, false, err
		}
		if err := s.credentialFitsScheme(); err != nil {
			return s, false, fmt.Errorf("%w: %v", errRefused, err)
		}
		if s.Scheme == "basic" && user != nil {
			if s.User, err = RunSecretRef(ctx, q, *user, project); err != nil {
				return s, false, err
			}
		}
	}
	return s, true, nil
}

// fileGrants are the tool credentials of the run's plan (env_versions.secrets: the entries its mode gets, environment.Compose's rule, the plan the readiness check reads too). A list
// the plan cannot give is refused for every run. Each goes through RunSecretRef, the one rule of which secrets a run may have: connector_only and another project's are refused.
func fileGrants(ctx context.Context, q Querier, plan environment.RunPlan, project string) ([]FileGrant, error) {
	if p := plan.Problem(environment.ProblemFiles); p != nil {
		return nil, fmt.Errorf("%w: %s", errRefused, p.Text)
	}
	var out []FileGrant
	for _, u := range plan.Files {
		ref, err := RunSecretRef(ctx, q, u.Secret, project)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: the environment gives the file %s from a secret that does not exist any more (id %d)", errRefused, u.File, u.Secret)
		}
		if err != nil {
			return nil, err
		}
		if ref.Kind == string(integrations.ClassBroker) {
			return nil, fmt.Errorf("%w: the file %s names a Broker login, which only the broker uses and no run is given", errRefused, u.File)
		}
		out = append(out, FileGrant{File: u.File, Ref: ref})
	}
	return out, nil
}

// RunSecretRef reads the secret a run is to be given. It is the one place that decides which secrets a run may have: a secret marked connector_only (an ssh key: only the
// connector uses it) is never given to a run, and a secret under projects/<slug>/ is only for runs of that project (flat by rule, ops/openbao/PATHS.md). A refusal fails the
// grant, so the run is not started.
func RunSecretRef(ctx context.Context, q Querier, id int64, project string) (*SecretRef, error) {
	return lookupRef(ctx, q, "id", id, project, false)
}

// CheckRunSecret holds a secret to that rule for a screen: another project's and a connector-only one are refused, in the rule's words. Every other outcome refuses too.
func CheckRunSecret(ctx context.Context, q Querier, id int64, project string) error {
	if _, err := RunSecretRef(ctx, q, id, project); err != nil {
		return contract.Refuse(422, "%s", strings.TrimPrefix(err.Error(), "not allowed: "))
	}
	return nil
}

// connectorSecretRef is the same rule for the project's connector, read by the name its connector_config gives: a connector_only secret is exactly what it is for, and the project
// scope is the same (the secret of another project is refused).
func connectorSecretRef(ctx context.Context, q Querier, name, project string) (*SecretRef, error) {
	return lookupRef(ctx, q, "name", name, project, true)
}

func lookupRef(ctx context.Context, q Querier, col string, key any, project string, forConnector bool) (*SecretRef, error) {
	var sr SecretRef
	var p string
	var connectorOnly bool
	var session int64
	live := ""
	if col == "name" { // a name may be used again by a new row: the removed one is a tombstone, never the credential a run is given
		live = " AND removed_at IS NULL"
	}
	if err := q.QueryRow(ctx, `SELECT name, bao_path, bao_field, connector_only, kind, coalesce(session_chat,0) FROM ao.secret_refs WHERE `+col+`=$1`+live, key).Scan(&sr.Name, &p, &sr.Field, &connectorOnly, &sr.Kind, &session); err != nil {
		return nil, err
	}
	var err error
	if sr.Mount, sr.Path, err = splitPath(p); err != nil {
		return nil, err
	}
	// the one rule (pkg/domain/integrations CredentialAllowed): the Credentials page's pickers and every save call it too
	c := integrations.Credential{Name: sr.Name, ConnectorOnly: connectorOnly, SessionChat: session, Vault: integrations.VaultRef{Mount: sr.Mount, Path: sr.Path, Field: sr.Field}}
	if err := integrations.CredentialAllowed(c, project, forConnector); err != nil {
		return nil, fmt.Errorf("%w: %v", errRefused, err)
	}
	return &sr, nil
}

// brokerScheme says the scheme is one of the two sign-ins that use a broker login.
func brokerScheme(scheme string) bool {
	return scheme == integrations.SignInOAuthRefresh || scheme == integrations.SignInSSHKey
}

// credentialFitsScheme holds the server's credential to its class by type: a broker login (client secret, refresh token, private key) only to the two sign-ins that use it, and those two
// to nothing else. sign() and the SSH tool ask it again at the moment of use.
func (s ServerGrant) credentialFitsScheme() error {
	if s.Cred == nil {
		return nil
	}
	isBroker := s.Cred.Kind == string(integrations.ClassBroker)
	switch {
	case isBroker && !brokerScheme(s.Scheme):
		return fmt.Errorf("the credential of %s is a Broker login, which only an OAuth refresh-token or an SSH sign-in may present; it is not sent as a %q credential", s.Name, s.Scheme)
	case !isBroker && brokerScheme(s.Scheme):
		return fmt.Errorf("the %s sign-in of %s needs a credential of class Broker login", s.Scheme, s.Name)
	}
	return nil
}
