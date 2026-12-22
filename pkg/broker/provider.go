package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/domain/integrations"
)

// providerSeconds is how long one admin verb of a provider module may take (a check, a model list): it asks one public API.
const providerSeconds = 30

// providerCall is POST /provider/<name>/<verb> on the admin socket (design M3 §4.3): one admin verb of the provider's module, run as the broker from the root-owned connectors
// directory, in connector.ProviderWork (a provider is of no project). The body is the verb's input; the broker adds the row's auth and base_url. The provider's key, when it
// has one, is read from the vault for this call and given to the module only, as PROVIDER_SECRET; the runner takes its value out of the answer, and the hand-out is recorded
// (the name, never the value) as runEnv records a run's. A run's own key never goes this way: it is runEnv's, by the grant.
func (a *Admin) providerCall(w http.ResponseWriter, r *http.Request) {
	name, verb := r.PathValue("name"), r.PathValue("verb")
	var in map[string]any
	if body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16)); err != nil || (len(body) > 0 && json.Unmarshal(body, &in) != nil) {
		http.Error(w, "the body must be one JSON object", http.StatusBadRequest)
		return
	}
	out, status, err := a.runProviderVerb(r.Context(), name, verb, in)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

// runProviderVerb is one admin verb of the named provider's module. On failure it returns the HTTP status that says why.
func (a *Admin) runProviderVerb(ctx context.Context, name, verb string, in map[string]any) ([]byte, int, error) {
	if verb == "manifest" || !connector.InProfile(integrations.ProviderProfile, verb) {
		return nil, http.StatusBadRequest, fmt.Errorf("%q is not an admin verb of a provider module (check, models, model_info)", verb)
	}
	if a.Connectors == nil {
		return nil, http.StatusServiceUnavailable, errors.New("this broker has no connectors configured (AO_CONNECTOR_DIR)")
	}
	var module *string
	var cfgRaw []byte
	var baseURL, auth string
	var ref *int64
	if err := a.B.Pool.QueryRow(ctx, `SELECT module, module_config, base_url, auth, secret_ref_id FROM ao.providers WHERE name=$1 AND removed_at IS NULL`, name).Scan(&module, &cfgRaw, &baseURL, &auth, &ref); err != nil {
		return nil, http.StatusNotFound, fmt.Errorf("there is no model provider %q", name)
	}
	if module == nil {
		return nil, http.StatusConflict, fmt.Errorf("the model provider %s was added by hand, before provider modules: no module answers for it", name)
	}
	raw, err := a.Connectors.Run(ctx, *module, connector.ProviderWork, "manifest", nil, map[string]any{connlimit.Key: manifestSeconds}, nil)
	if err != nil {
		return nil, providerStatus(err), fmt.Errorf("the provider module %s: %w", *module, err)
	}
	o := connector.ReadOffered(*module, raw)
	switch {
	case o.Provider == nil:
		return nil, http.StatusConflict, fmt.Errorf("the connector %s that provider %s names is not a provider module (its profile is %s)", *module, name, o.Manifest.ProfileName())
	case !o.Provider.Offers(verb):
		return nil, http.StatusConflict, fmt.Errorf("the provider module %s does not offer %s", *module, verb)
	}
	cfg := map[string]any{}
	if json.Unmarshal(cfgRaw, &cfg) != nil || cfg == nil {
		cfg = map[string]any{}
	}
	cfg[connlimit.Key] = providerSeconds
	if in == nil {
		in = map[string]any{}
	}
	in["auth"], in["base_url"] = auth, baseURL
	var secrets map[string]string
	// The Max token rule (design M3, 2026-11-19): a subscription token is used only by the Claude CLI inside runs. Its module checks only its form, so it is handed to the
	// module for check alone; the model list and limits of such a provider are the module's known models, asked with no key at all.
	if ref != nil && (auth != string(integrations.AuthAnthropicOAuth) || verb == "check") {
		v, status, err := a.providerKey(ctx, *ref, name, "provider module "+*module+" ("+verb+")", "handed to provider module "+*module+" for its "+verb+" of provider "+name+" (value not recorded)")
		if err != nil {
			return nil, status, err
		}
		secrets = map[string]string{"PROVIDER_SECRET": v}
	}
	out, err := a.Connectors.Run(ctx, *module, connector.ProviderWork, verb, in, cfg, secrets)
	if err != nil {
		return nil, providerStatus(err), err
	}
	return out, 0, nil
}

func providerStatus(err error) int {
	switch {
	case errors.Is(err, connector.ErrRequest):
		return http.StatusBadRequest
	case errors.Is(err, connector.ErrNotInstalled):
		return http.StatusInternalServerError
	}
	return http.StatusBadGateway
}

// ProviderCall asks the broker for one admin verb of the provider's module (POST /provider/<name>/<verb>); the answer is the module's JSON.
func (c AdminClient) ProviderCall(ctx context.Context, provider, verb string, in map[string]any) ([]byte, error) {
	if in == nil {
		in = map[string]any{}
	}
	return c.postFor(ctx, "/provider/"+url.PathEscape(provider)+"/"+url.PathEscape(verb), in, (providerSeconds+15)*time.Second)
}

// ProviderBroker is the broker's admin socket as the providers service's broker (pkg/service/integrations ProviderBroker).
type ProviderBroker struct{ C AdminClient }

// ProviderModules is the installed connectors whose profile is provider, each with its manifest or why it could not be read.
func (b ProviderBroker) ProviderModules(ctx context.Context) ([]integrations.ProviderModule, error) {
	all, err := b.C.Installed(ctx)
	if err != nil {
		return nil, err
	}
	var out []integrations.ProviderModule
	for _, o := range all {
		if o.Provider == nil {
			continue
		}
		out = append(out, integrations.ProviderModule{Name: o.Name, Manifest: *o.Provider, Err: o.Err})
	}
	return out, nil
}

// ProviderCall is one admin verb of the provider's module. A refusal keeps the broker's words, which name the module and the call, never the key (the runner takes the key's
// value out of whatever the module printed).
func (b ProviderBroker) ProviderCall(ctx context.Context, provider, verb string, in map[string]any) ([]byte, error) {
	out, err := b.C.ProviderCall(ctx, provider, verb, in)
	var ae *AdminError
	if errors.As(err, &ae) {
		return nil, fmt.Errorf("%s", strings.TrimSpace(ae.Body))
	}
	return out, err
}

// providerKey reads the key of provider (the secret_refs row ref) from the vault for a call the broker makes itself. It is recorded before it is used, the name and never the value, as
// runEnv records a run's: usedBy goes on the secret's last-used row and words end the history line ("provider key <name> <words>"). The status says why a refusal was one.
func (a *Admin) providerKey(ctx context.Context, ref int64, provider, usedBy, words string) (string, int, error) {
	if a.B.Vault == nil {
		return "", http.StatusServiceUnavailable, errors.New("the broker has no vault")
	}
	sr, err := RunSecretRef(ctx, a.B.Pool, ref, "") // the one rule (CredentialAllowed): a provider's key is shared, never connector-only nor a project's
	if err != nil {
		return "", http.StatusForbidden, fmt.Errorf("the key of provider %s cannot be used: %v", provider, shorten(err))
	}
	v, err := a.B.Vault.Read(ctx, sr.Mount, sr.Path, sr.Field)
	if err != nil {
		return "", http.StatusBadGateway, fmt.Errorf("the key %s cannot be read: %v", sr.Name, shorten(err))
	}
	// recorded before the call runs: the value has left the vault for it, whatever the call then does with it
	actor, err := a.B.systemActor(ctx)
	if err == nil {
		a.B.Pool.Exec(ctx, `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, sr.Name, usedBy)
		err = a.B.recordHandout(ctx, actor, 0, "provider key "+sr.Name+" "+words)
	}
	if err != nil {
		return "", http.StatusInternalServerError, err
	}
	return v, 0, nil
}
