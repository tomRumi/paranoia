package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/domain/integrations"
)

// connectorCall is POST /connector/<project>/<verb> on the admin socket (design 4.6): the app (engine, web) asks the broker to call the project's connector, and the broker runs it as
// itself, from the root-owned path, with a timeout. The body is the verb's input (a JSON object, or empty). The answer is the connector's own, checked against the contract.
//
// The project's row says which connector it has and what config; the config is {"secrets": {"<ENV NAME>": "<secret name>"}, ...the rest, non-secret}. Only the secrets named there reach
// the process, as env, read here from the vault for this call; the app never holds one. Which secrets a project may name is the rule of lookupRef (its own, and the connector_only ones).
func (a *Admin) connectorCall(w http.ResponseWriter, r *http.Request) {
	slug, verb := r.PathValue("project"), r.PathValue("verb")
	var in map[string]any
	if body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err != nil || (len(body) > 0 && json.Unmarshal(body, &in) != nil) {
		http.Error(w, "the body must be one JSON object", http.StatusBadRequest)
		return
	}
	if verb == "repo_delete" { // only a project's delete runs it, through POST /purge/<project> (purge.go)
		http.Error(w, "repo_delete runs only as part of the project's delete", http.StatusBadRequest)
		return
	}
	out, status, err := a.runVerb(r.Context(), slug, verb, in)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

// runVerb is one connector call for the project's slug: its row, its config, its named secrets, the runner. On failure it returns the HTTP status that says why.
func (a *Admin) runVerb(ctx context.Context, slug, verb string, in map[string]any) ([]byte, int, error) {
	if !connector.ValidVerb(verb) {
		return nil, http.StatusBadRequest, fmt.Errorf("%q is not a verb of the connector contract (%v)", verb, connector.Verbs)
	}
	pc, status, err := a.projectConnector(ctx, slug)
	if err != nil {
		return nil, status, err
	}
	var secrets map[string]string
	if connector.NeedsSecrets(verb) {
		if secrets, status, err = a.connectorSecrets(ctx, slug, pc.named, "the connector of "+slug); err != nil {
			return nil, status, err
		}
	}
	out, err := a.Connectors.Run(ctx, pc.name, slug, verb, in, pc.cfg, secrets)
	switch {
	case errors.Is(err, connector.ErrRequest):
		return nil, http.StatusBadRequest, err
	case errors.Is(err, connector.ErrNotInstalled):
		return nil, http.StatusInternalServerError, err
	case err != nil:
		return nil, http.StatusBadGateway, err
	}
	return out, 0, nil
}

// projectConn is a project's connector as its row names it: the installed name, the non-secret config, and the secrets the config names (environment name -> secret name).
type projectConn struct {
	name  string
	cfg   map[string]any
	named map[string]string
	host  string // the code host the call is built from; "" = configured by hand
}

// projectConnector reads the project's connector row. On failure it returns the HTTP status that says why (409: the project has no connector).
func (a *Admin) projectConnector(ctx context.Context, slug string) (projectConn, int, error) {
	var pc projectConn
	if a.Connectors == nil {
		return pc, http.StatusServiceUnavailable, errors.New("this broker has no connectors configured (AO_CONNECTOR_DIR)")
	}
	var name, repo *string
	var raw []byte
	var hostID *int64
	if err := a.B.Pool.QueryRow(ctx, `SELECT connector, connector_config, code_host_id, repo FROM ao.projects WHERE slug=$1`, slug).Scan(&name, &raw, &hostID, &repo); err != nil {
		return pc, http.StatusNotFound, fmt.Errorf("no project %q", slug)
	}
	if name == nil {
		return pc, http.StatusConflict, fmt.Errorf("the project %s has no connector", slug)
	}
	if json.Unmarshal(raw, &pc.cfg) != nil || pc.cfg == nil {
		return pc, http.StatusInternalServerError, fmt.Errorf("the connector config of %s is not a JSON object", slug)
	}
	if hostID != nil && repo != nil { // a project on a code host (design M3 §5.3): the call is built from the host, and the keys the row keeps for a rollback are not read
		h, err := a.codeHost(ctx, `h.id=$1`, *hostID)
		if err != nil {
			return pc, http.StatusInternalServerError, fmt.Errorf("the code host of %s cannot be read: %v", slug, shorten(err))
		}
		if h.Token == nil {
			return pc, http.StatusConflict, fmt.Errorf("the code host %s of %s has no bot token yet: set it on Integrations, Code hosts", h.Name, slug)
		}
		pc.name, pc.host = h.Module, h.Name
		pc.cfg, pc.named = integrations.EffectiveConfig(h, *repo, pc.cfg)
		return pc, 0, nil
	}
	pc.name, pc.named = *name, map[string]string{}
	if sec, ok := pc.cfg["secrets"].(map[string]any); ok {
		for env, v := range sec {
			s, ok := v.(string)
			if !ok {
				return pc, http.StatusInternalServerError, fmt.Errorf("the connector config of %s: the secret for %s must be a name", slug, env)
			}
			pc.named[env] = s
		}
	}
	delete(pc.cfg, "secrets")
	return pc, 0, nil
}

// GitRemote is the answer of POST /git/<project>. OK false: the project's repository is the bare one on this box only.
type GitRemote struct {
	OK    bool   `json:"ok"`
	URL   string `json:"url,omitempty"`
	Base  string `json:"base,omitempty"`
	Token string `json:"token,omitempty"`
	User  string `json:"user,omitempty"` // the user name git presents with the token (HTTP basic); "" = the token alone
}

// gitRemote is POST /git/<project>: where the project's repository is on the code host, and the token for ONE git call of the app's gitsync (R35: the helper containers keep no network;
// the app's git talks to the host on the product's own bare repository only). The project's code connector says where, in its manifest asked with the project's config (no network),
// and which of the project's connector secrets git presents; that one secret is read here, and its hand-out recorded like a connector's (the name, never the value). A project with
// no connector, or one whose connector names no repository (a site connector), answers ok false.
func (a *Admin) gitRemote(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("project")
	pc, status, err := a.projectConnector(r.Context(), slug)
	if status == http.StatusConflict {
		writeJSON(w, GitRemote{})
		return
	} else if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	raw, err := a.Connectors.Run(r.Context(), pc.name, slug, "manifest", nil, pc.cfg, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	var m connector.Manifest
	if json.Unmarshal(raw, &m) != nil || m.Git == nil {
		writeJSON(w, GitRemote{})
		return
	}
	secret, ok := pc.named[m.Git.TokenEnv]
	if !ok {
		http.Error(w, fmt.Sprintf("the connector config of %s names no secret for %s, which git presents to %s", slug, m.Git.TokenEnv, m.Git.URL), http.StatusConflict)
		return
	}
	tok, status, err := a.connectorSecrets(r.Context(), slug, map[string]string{m.Git.TokenEnv: secret}, "git for the repository of "+slug)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, GitRemote{OK: true, URL: m.Git.URL, Base: m.Git.Base, Token: tok[m.Git.TokenEnv], User: m.Git.User})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// HealthWords asks the project's connector for its `health` (design 4.6) and says in words what is wrong with the target ("" when it works). It is the broker's own look when it has to
// believe a tester (Broker.Health); the broker knows no outside system either.
func (a *Admin) HealthWords(ctx context.Context, projectID int64, touched []string) (string, error) {
	var slug string
	if err := a.B.Pool.QueryRow(ctx, `SELECT slug FROM ao.projects WHERE id=$1 AND connector IS NOT NULL`, projectID).Scan(&slug); err != nil {
		return "", nil // no connector: no outside system to ask
	}
	out, _, err := a.runVerb(ctx, slug, "health", map[string]any{"touched": touched})
	if err != nil {
		return "", err
	}
	h, err := connector.ParseHealth(out)
	if err != nil {
		return "", err
	}
	if h.Bad() {
		return h.Words(), nil
	}
	return "", nil
}

// connectorSecrets reads the values of the named secrets for one call, and records each hand-out to `to` (the name, never the value) as runEnv does for a run.
func (a *Admin) connectorSecrets(ctx context.Context, slug string, named map[string]string, to string) (map[string]string, int, error) {
	if len(named) == 0 {
		return nil, 0, nil
	}
	if a.B.Vault == nil {
		return nil, http.StatusServiceUnavailable, errors.New("the broker has no vault")
	}
	envs := make([]string, 0, len(named))
	for env := range named {
		envs = append(envs, env)
	}
	sort.Strings(envs)
	actor, err := a.B.systemActor(ctx)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	out := map[string]string{}
	for _, env := range envs {
		sr, err := connectorSecretRef(ctx, a.B.Pool, named[env], slug)
		if err != nil {
			return nil, http.StatusForbidden, fmt.Errorf("the connector of %s cannot have the secret %q: %v", slug, named[env], shorten(err))
		}
		v, err := a.B.Vault.Read(ctx, sr.Mount, sr.Path, sr.Field)
		if err != nil {
			return nil, http.StatusBadGateway, fmt.Errorf("the secret %s cannot be read: %v", sr.Name, shorten(err))
		}
		a.B.Pool.Exec(ctx, `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, sr.Name, strings.TrimPrefix(to, "the "))
		if err := a.B.recordHandout(ctx, actor, 0, "secret "+sr.Name+" handed to "+to); err != nil {
			return nil, http.StatusInternalServerError, err // nothing is returned: the values read so far stay here
		}
		out[env] = v
	}
	return out, 0, nil
}

// manifestSeconds is how long the listing waits for one connector's manifest: it only says what the connector is, so a slow one is shown as not answering, not waited for.
const manifestSeconds = 5

// connectors is GET /connectors: every connector installed (site and code connectors, and the provider modules: design M3 §4.1) under the broker's connector directory (pkg/connector Installed), each asked its manifest with an empty config, in the reserved work directory connector.CatalogWork (no project's). The app
// cannot read the directory (root's), so this is how the settings page knows what the owner may pick.
func (a *Admin) connectors(w http.ResponseWriter, r *http.Request) {
	if a.Connectors == nil {
		http.Error(w, "this broker has no connectors configured (AO_CONNECTOR_DIR)", http.StatusServiceUnavailable)
		return
	}
	out := []connector.Offered{}
	for _, name := range a.Connectors.Installed() {
		raw, err := a.Connectors.Run(r.Context(), name, connector.CatalogWork, "manifest", nil, map[string]any{connlimit.Key: manifestSeconds}, nil)
		if err != nil {
			out = append(out, connector.Offered{Name: name, Err: err.Error()})
			continue
		}
		out = append(out, connector.ReadOffered(name, raw)) // a provider module's listing carries its whole manifest (design M3 §4.1)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
