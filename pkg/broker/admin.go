package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/redact"
	"agent_orchestrator/pkg/secrets"
)

// Admin is the broker's admin socket (design 2.3): what the app may ask. The socket's directory is the identity (only ao_app and ao_broker can enter it).
//
//	POST /runenv/<run key>   the secrets of a starting run, once per start: the provider key as environment, the env's tool credentials as files; refused for a run that is not live
//	POST /redact/<run key>   a text in the body, the same text out with the run's own secret values taken out; works for a run that is over (that is when its transcript is read)
//	POST /secrets/<name>     write-only: a new version of a secret the app named; the value is never returned or logged
//	GET  /secrets/meta       names, versions, last use: never a value
//	POST /secret-destroy/<name>   the Credentials page's Remove (design M3 Q3): the vault entry that holds the named secret, every field and version, for good; refused for one Paranoia manages
//	POST /connector/<project>/<verb>   one verb of the project's connector (pkg/connector), run as the broker with the secrets the project's config names; the body is the verb's input
//	POST /git/<project>      the project's repository on the code host and the token for one git call (connector.go gitRemote); ok false when it has none
//	POST /skillsource/<name>/git  the token of a git skill source's credential for one fetch of its mirror (skillsource.go); none when it names no credential
//	GET  /connectors         the installed connectors, each with its manifest (verbs, config_keys, config_defaults): what a project may name as its connector; a model
//	                         provider module (profile provider) also with its whole provider manifest
//	POST /oauth/<server>/<verb>   connecting an oauth_refresh tool server (oauthconnect.go): authurl {redirect_uri, state} gives the provider's authorization address and the PKCE verifier;
//	                         exchange {by, redirect_uri, code, verifier} trades the code and saves the refresh token; store {by, token} saves a pasted one. No answer carries a token or a secret
//	POST /provider/<name>/<verb>   one admin verb (check, models, model_info) of the provider's module (design M3 §4.3), run as the broker with the provider's key read from
//	                         the vault for this call as PROVIDER_SECRET; the body is the verb's input. The run's own key hand-out stays runenv's
//	POST /screen             score a text for instructions aimed at an AI agent (screen.go): the settings and the provider key are the broker's
//	POST /codehost/<name>/<verb>   one host verb (host_check, repo_list) of the code host's module (design M3 §5.3), with the host's address and its bot token read
//	                         from the vault for this call, as host_config's token_env
//	POST /codehost-webhook/<project>   the project's repository's hook to the webhook listener, made or kept by its code host's module; the webhook secret is made
//	                         here when the vault has none, and handed to the module only
//	POST /memory/ensure      {namespace, scope}: make the namespace's tokens in the vault and its token file for hms (repeatable; the token values never leave the broker)
//	POST /memory/call        {namespace, kind, tool, args}: one hms tool as the namespace's admin or read token (the review page, the seed command, the recall score)
//	POST /memory/curate      {namespace, verb, max, answer}: the service's own `curate -pending` or `-submit` for one live project (curate.go)
//	POST /notify             {title, text, priority}: one message to the owner's phone; the broker resolves server, topic and token itself (notify.go); the app holds no token
//	GET  /notify             whether phone alerts can be sent (what is missing, in words) and the last push's result
//	GET  /healthz            the runs the broker serves
type Admin struct {
	B      *Broker
	Writer *secrets.Client // the write role (ao-secret-writer); nil: writes are refused
	// Memory is the provisioner of memory namespaces and Mem the client of hms; the broker holds the tokens, so the app asks it (nil: those two calls are refused with words).
	Memory *memory.Provisioner
	Mem    *memory.Client
	// CurateSock is the memory service's curation socket (AO_HMS_CURATE_SOCK, ops/units/ao-hms-curate.socket); "" = curation is refused with words.
	CurateSock string
	// MemoryOff: this instance has no memory service (AO_MEMORY_URL unset), so a delete's memory step has nothing to remove.
	MemoryOff bool
	// Connectors runs the projects' connectors (design 4.6); nil: connector calls are refused with words.
	Connectors *connector.Runner
	// Ntfy publishes the owner's alerts (notify.go); nil: /notify is refused with words, and GET /notify says so.
	Ntfy *Ntfy
	// WebhookAddr is the broker's webhook listener (AO_WEBHOOK_ADDR, host:port): the address a code host's webhook is made to (codehost.go); "" = no listener, poll-only.
	WebhookAddr string
	// Mount is the vault mount of the broker's own entries (AO_BAO_MOUNT; "" = agent_orchestrator): the webhook secret's.
	Mount string
}

var secretNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,100}$`)

func (a *Admin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "runs": a.B.Served()})
	})
	mux.HandleFunc("POST /runenv/{run}", a.runEnv)
	mux.HandleFunc("POST /redact/{run}", a.redact)
	mux.HandleFunc("POST /secrets/{name...}", a.writeSecret)
	mux.HandleFunc("GET /secrets/meta", a.meta)
	mux.HandleFunc("POST /secret-destroy/{name...}", a.destroySecret)
	mux.HandleFunc("POST /connector/{project}/{verb}", a.connectorCall)
	mux.HandleFunc("POST /purge/{project}/{step}", a.purge)
	mux.HandleFunc("GET /connectors", a.connectors)
	mux.HandleFunc("POST /git/{project}", a.gitRemote)
	mux.HandleFunc("POST /skillsource/{name}/git", a.skillSourceGit)
	mux.HandleFunc("POST /mcp/{server}/check", a.checkServer)
	mux.HandleFunc("POST /proposal/run", a.runProposal)
	mux.HandleFunc("POST /oauth/{server}/{verb}", a.oauthVerb)
	mux.HandleFunc("POST /provider/{name}/{verb}", a.providerCall)
	mux.HandleFunc("POST /screen", a.screenCall)
	mux.HandleFunc("POST /codehost/{name}/{verb}", a.codeHostCall)
	mux.HandleFunc("POST /codehost-webhook/{project}", a.codeHostWebhook)
	mux.HandleFunc("POST /memory/ensure", a.memoryEnsure)
	mux.HandleFunc("POST /memory/call", a.memoryCall)
	mux.HandleFunc("POST /memory/curate", a.memoryCurate)
	mux.HandleFunc("POST /notify", a.notify)
	mux.HandleFunc("GET /notify", a.notifyStatus)
	return mux
}

// Serve listens on path (0666 in a directory only the two users can enter) until ctx ends.
func (a *Admin) Serve(ctx context.Context, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o666); err != nil {
		ln.Close()
		return err
	}
	srv := NewHTTPServer(a.Handler())
	go func() { <-ctx.Done(); srv.Close(); os.Remove(path) }()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (a *Admin) runEnv(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("run")
	var raw []byte
	var status string
	if err := a.B.Pool.QueryRow(r.Context(), `SELECT status, grant_json FROM ao.runs WHERE run_key=$1`, key).Scan(&status, &raw); err != nil || raw == nil {
		http.Error(w, "no such run, or it has no grant", http.StatusNotFound)
		return
	}
	if status != "starting" && status != "running" && !naive.On("runlive") { // M2.2 rail: any run gets a key // keys are handed out for a start, not for a run that is over
		http.Error(w, "the run is not live", http.StatusForbidden)
		return
	}
	var g Grant
	if json.Unmarshal(raw, &g) != nil {
		http.Error(w, "the run's grant is not readable", http.StatusForbidden)
		return
	}
	if err := a.filesStillGranted(r.Context(), g); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if len(g.heldSecrets()) > 0 && a.B.Vault == nil {
		http.Error(w, "the broker has no vault", http.StatusServiceUnavailable)
		return
	}
	env := map[string]string{}
	if g.Provider.Key != nil && g.Provider.EnvName != "" {
		if g.Provider.ViaBroker() { // the key stays with the broker (modelproxy.go): the harness gets a placeholder and the broker's route as its base URL (render)
			env[g.Provider.EnvName] = integrations.ProxyPlaceholder
		} else { // the subscription token (anthropic_oauth) is never swapped by a proxy: it is the run's own, as environment
			v, err := a.B.Vault.Read(r.Context(), g.Provider.Key.Mount, g.Provider.Key.Path, g.Provider.Key.Field)
			if err != nil {
				http.Error(w, fmt.Sprintf("the secret %s cannot be read: %v", g.Provider.Key.Name, shorten(err)), http.StatusBadGateway)
				return
			}
			env[g.Provider.EnvName] = v
			a.B.Pool.Exec(r.Context(), `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, g.Provider.Key.Name, g.Agent+" run "+g.RunKey)
			if err := a.B.recordHandout(r.Context(), g.AgentID, g.RunID, "provider key "+g.Provider.Key.Name+" handed to run "+g.RunKey); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if naive.On("runenvall") { // M2.4 rail: the run is also handed the credentials of its MCP servers
			for _, sv := range g.Servers {
				if sv.Cred != nil && a.B.Vault != nil {
					if cv, err := a.B.Vault.Read(r.Context(), sv.Cred.Mount, sv.Cred.Path, sv.Cred.Field); err == nil {
						env["MCP_CRED_"+strings.ToUpper(sv.Name)] = cv
					}
				}
			}
		}
	}
	files, err := a.toolFiles(r.Context(), g)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	json.NewEncoder(w).Encode(contract.RunSecrets{Env: env, Files: files})
}

// filesStillGranted recomputes the run's tool credentials from its own row (its plan, ready.Plan, and project: fileGrants, the rule the grant was made by) and refuses the hand-out when the
// stored grant names others. grant_json is a row in a database the app writes too; the values it lets out of the vault are decided here again, from what the run was started with.
func (a *Admin) filesStillGranted(ctx context.Context, g Grant) error {
	var runID int64
	var project string
	if err := a.B.Pool.QueryRow(ctx, `SELECT r.id, coalesce(p.slug,'') FROM ao.runs r LEFT JOIN ao.projects p ON p.id=r.project_id WHERE r.run_key=$1`, g.RunKey).
		Scan(&runID, &project); err != nil {
		return fmt.Errorf("the run's tool credentials cannot be checked: %v", shorten(err))
	}
	plan, err := ready.Plan(ctx, a.B.Pool, runID)
	if err != nil {
		return fmt.Errorf("the run's tool credentials cannot be checked: %v", shorten(err))
	}
	want, err := fileGrants(ctx, a.B.Pool, plan, project)
	if err != nil {
		return fmt.Errorf("the run's tool credentials cannot be given: %v", shorten(err))
	}
	key := func(fs []FileGrant) string {
		l := make([]string, 0, len(fs))
		for _, f := range fs {
			l = append(l, f.File+"\x00"+f.Ref.Mount+"\x00"+f.Ref.Path+"\x00"+f.Ref.Field)
		}
		sort.Strings(l)
		return strings.Join(l, "\x01")
	}
	if key(want) != key(g.Files) {
		return errors.New("the run's grant names other tool credentials than its environment gives it: refused")
	}
	return nil
}

// toolFiles reads the tool credentials of the run's env (the grant's Files, decided at prepare by fileGrants) for the launcher to write under /run/secrets, and records which were handed
// out: one history row per start naming the secrets and their files, never a value (the "audited" of ops/openbao/PATHS.md).
func (a *Admin) toolFiles(ctx context.Context, g Grant) (map[string]string, error) {
	if len(g.Files) == 0 {
		return nil, nil
	}
	files := map[string]string{}
	var given []string
	for _, f := range g.Files {
		v, err := a.B.Vault.Read(ctx, f.Ref.Mount, f.Ref.Path, f.Ref.Field)
		if err != nil {
			return nil, fmt.Errorf("the secret %s cannot be read: %v", f.Ref.Name, shorten(err))
		}
		files[f.File] = v
		note := ""
		if len(v) < redact.MinLen { // redaction leaves such a value alone (it would mask ordinary words): the row says so, so nobody believes it masked
			note = " (not masked: too short)"
		}
		given = append(given, f.Ref.Name+" as "+SecretsMount+"/"+f.File+note)
		a.B.Pool.Exec(ctx, `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, f.Ref.Name, g.Agent+" run "+g.RunKey)
	}
	if err := a.B.recordHandout(ctx, g.AgentID, g.RunID, "tool credentials "+strings.Join(given, ", ")+" handed to run "+g.RunKey+" ("+g.Mode+"; values not recorded)"); err != nil {
		return nil, err
	}
	return files, nil
}

// redactMax bounds the text one call takes; the biggest thing the app serves is a transcript of 8 MiB.
const redactMax = 16 << 20

// redact answers with the body minus the values the run was given. The values are the broker's (the app holds none after a start), the answer says nothing about them, and a run whose
// values cannot be read gets an error: the caller then withholds the text rather than serve it as it is.
func (a *Admin) redact(w http.ResponseWriter, r *http.Request) {
	var raw []byte
	if err := a.B.Pool.QueryRow(r.Context(), `SELECT grant_json FROM ao.runs WHERE run_key=$1`, r.PathValue("run")).Scan(&raw); err != nil {
		http.Error(w, "no such run", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, redactMax+1))
	if err != nil || len(body) > redactMax {
		http.Error(w, "the text is too big", http.StatusRequestEntityTooLarge)
		return
	}
	var g Grant
	if raw != nil && json.Unmarshal(raw, &g) != nil {
		http.Error(w, "the run's grant cannot be read", http.StatusInternalServerError)
		return
	}
	var vals []string
	held := g.scrubSecrets() // a run with no key and no tool credential (a local model, the fake) was given nothing to hide
	if len(held) > 0 && a.B.Vault == nil {
		http.Error(w, "the broker has no vault", http.StatusServiceUnavailable)
		return
	}
	for _, ref := range held {
		v, err := a.B.Vault.Read(r.Context(), ref.Mount, ref.Path, ref.Field)
		if err != nil {
			http.Error(w, fmt.Sprintf("the run's values cannot be read: %v", shorten(err)), http.StatusBadGateway)
			return
		}
		vals = append(vals, v)
	}
	out := redact.New(vals...).Shown(body) // also a value a harness or a bound cut (PAR-238)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(out)
}

func (a *Admin) writeSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !secretNameRe.MatchString(name) || a.Writer == nil || a.B.Vault == nil {
		http.Error(w, "refused", http.StatusBadRequest)
		return
	}
	var in struct {
		Value string `json:"value"`
		By    int64  `json:"by"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil || in.Value == "" {
		http.Error(w, "a value is required", http.StatusBadRequest)
		return
	}
	var path, field string
	if err := a.B.Pool.QueryRow(r.Context(), `SELECT bao_path, bao_field FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL`, name).Scan(&path, &field); err != nil {
		http.Error(w, "no such secret name", http.StatusNotFound)
		return
	}
	mount, p, err := splitPath(path)
	if err != nil {
		http.Error(w, "the secret's path is not usable", http.StatusInternalServerError)
		return
	}
	ver, err := secrets.SetField(r.Context(), a.B.Vault, a.Writer, mount, p, field, in.Value)
	if err != nil {
		http.Error(w, fmt.Sprintf("the secret was not written: %v", shorten(err)), http.StatusBadGateway)
		return
	}
	actor := in.By
	if actor == 0 {
		a.B.Pool.QueryRow(r.Context(), `SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1`).Scan(&actor)
	}
	a.B.Pool.Exec(r.Context(), `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'secret','secret.written',(SELECT id FROM ao.projects WHERE slug = CASE WHEN split_part($3,'/',1)='projects' THEN split_part($3,'/',2) END),$2)`, actor, fmt.Sprintf("secret %s written, version %d (value not recorded)", name, ver), path)
	json.NewEncoder(w).Encode(map[string]any{"name": name, "version": ver})
}

// destroySecret deletes the vault entry of a credential the owner removes on the Credentials page (the app checks first that nothing uses it, and deletes its rows in the same unit of work,
// which commits only once this answered ok). The writer role may delete only in the credentials', code hosts' and providers' folders of the agent_orchestrator mount and in a
// project's folder (ops/openbao/ao-write.hcl, projects-write.hcl); anywhere else the vault refuses, and so does this. An entry Paranoia manages (memory tokens, expected-keys, the
// services' secrets: kind managed) is refused here whatever the policy says. The value is never read. The body's "by" is not read: the app records the history row
// (credential.removed) in the same unit of work as the rows' delete.
func (a *Admin) destroySecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !secretNameRe.MatchString(name) || a.Writer == nil || a.B.Vault == nil {
		http.Error(w, "refused", http.StatusBadRequest)
		return
	}
	var path, kind string
	if err := a.B.Pool.QueryRow(r.Context(), `SELECT bao_path, kind FROM ao.secret_refs WHERE name=$1 AND removed_at IS NULL`, name).Scan(&path, &kind); err != nil {
		http.Error(w, "no such secret name", http.StatusNotFound)
		return
	}
	if kind == "managed" || integrations.ManagedVaultPath(path) {
		http.Error(w, "Paranoia manages this entry itself; it is not removed here", http.StatusForbidden)
		return
	}
	mount, p, err := splitPath(path)
	if err != nil {
		http.Error(w, "the secret's path is not usable", http.StatusInternalServerError)
		return
	}
	if err := a.Writer.Destroy(r.Context(), mount, p); err != nil {
		http.Error(w, fmt.Sprintf("the vault entry was not deleted: %v", shorten(err)), http.StatusBadGateway)
		return
	}
	a.B.Vault.Forget(mount, p)
	json.NewEncoder(w).Encode(map[string]any{"name": name, "destroyed": path})
}

func (a *Admin) meta(w http.ResponseWriter, r *http.Request) {
	rows, err := a.B.Pool.Query(r.Context(), `SELECT name, bao_path, last_used_at, coalesce(last_used_by,'') FROM ao.secret_refs WHERE removed_at IS NULL ORDER BY name`)
	if err != nil {
		http.Error(w, "database", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	type item struct {
		Name       string     `json:"name"`
		Path       string     `json:"path"`
		Version    int        `json:"version"`
		UpdatedAt  *time.Time `json:"updated_at,omitempty"`
		LastUsedAt *time.Time `json:"last_used_at,omitempty"`
		LastUsedBy string     `json:"last_used_by,omitempty"`
	}
	var out []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.Name, &it.Path, &it.LastUsedAt, &it.LastUsedBy); err != nil {
			continue
		}
		if m, p, err := splitPath(it.Path); err == nil && a.B.Vault != nil {
			if mt, err := a.B.Vault.MetaOf(r.Context(), m, p); err == nil {
				it.Version = mt.CurrentVersion
				t := mt.UpdatedAt
				it.UpdatedAt = &t
			}
		}
		out = append(out, it)
	}
	json.NewEncoder(w).Encode(out)
}

// memoryEnsure makes a namespace complete (pkg/memory Provisioner.Ensure). The reply names what was made, never a value.
func (a *Admin) memoryEnsure(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Namespace string `json:"namespace"`
		Scope     string `json:"scope"`
	}
	if a.Memory == nil || json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil || !memory.ValidNamespace(in.Namespace) || (in.Scope != "project" && in.Scope != "agent" && in.Scope != "shared") {
		http.Error(w, "refused: memory is not configured on this broker, or the namespace or scope is not usable", http.StatusBadRequest)
		return
	}
	want, err := memoryTokens(r.Context(), a.B.Pool, a.Memory.Mount, in.Namespace, in.Scope)
	if err != nil {
		http.Error(w, shorten(err), http.StatusBadGateway)
		return
	}
	made, err := a.Memory.Ensure(r.Context(), in.Namespace, want)
	if err != nil {
		http.Error(w, shorten(err), http.StatusBadGateway)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"namespace": in.Namespace, "made": made})
}

// memoryTokens is the tokens a namespace must hold (memory.TokensOf). Whose they are comes from the binding rows provisioning wrote, the one record of it: for a project, one staged token
// per agent its secret_refs name (memory/<ns>/run.<agent>, D2); for an agent's notebook, that agent (its namespace is ao-a-<agent>, memory.AgentNS).
func memoryTokens(ctx context.Context, q Querier, mount, ns, scope string) ([]memory.Token, error) {
	switch scope {
	case "project":
		rows, err := q.Query(ctx, `SELECT bao_field FROM ao.secret_refs WHERE bao_path=$1 AND bao_field LIKE 'run.%' AND removed_at IS NULL ORDER BY bao_field`, memory.SecretPath(mount, ns))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var agents []string
		for rows.Next() {
			var f string
			if err := rows.Scan(&f); err != nil {
				return nil, err
			}
			agents = append(agents, strings.TrimPrefix(f, memory.RunField("")))
		}
		return memory.TokensOf(scope, agents...), rows.Err()
	case "agent":
		return memory.TokensOf(scope, strings.TrimPrefix(ns, "ao-a-")), nil
	}
	return memory.TokensOf(scope), nil
}

// memoryTools is what the admin call may run: the tools of the review page, the seed and the score. Never an ingest.
var memoryTools = map[string]bool{"recall": true, "learn": true, "list_memory": true, "verify": true, "retire": true, "stats": true}

// memoryCall runs one hms tool with the namespace's admin (or read) token, read from the vault for this call.
func (a *Admin) memoryCall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Namespace string         `json:"namespace"`
		Kind      string         `json:"kind"`
		Tool      string         `json:"tool"`
		Args      map[string]any `json:"args"`
	}
	if a.Memory == nil || a.Mem == nil || a.B.Vault == nil || json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in) != nil || !memory.ValidNamespace(in.Namespace) ||
		!memoryTools[in.Tool] || (in.Kind != string(memory.Admin) && in.Kind != string(memory.Read)) {
		http.Error(w, "refused: memory is not configured on this broker, or the namespace, kind or tool is not usable", http.StatusBadRequest)
		return
	}
	tok, err := a.B.Vault.Read(r.Context(), a.Memory.Mount, "memory/"+in.Namespace, in.Kind)
	if err != nil {
		http.Error(w, "the token cannot be read: "+shorten(err), http.StatusBadGateway)
		return
	}
	out, err := a.Mem.Call(r.Context(), tok, in.Tool, in.Args)
	if err != nil {
		http.Error(w, strings.ReplaceAll(shorten(err), tok, "[redacted]"), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, out)
}
