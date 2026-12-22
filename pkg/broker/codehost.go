package broker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/secrets"
)

// codeHostSeconds is how long one host verb (host_check, repo_list) or the webhook call may take.
const codeHostSeconds = 30

// webhookPath is the broker's own entry of the code host's webhook secret (ops/openbao/PATHS.md), under the mount; Webhook reads it for each delivery.
const webhookPath, webhookField = "services/forgejo-webhook", "secret"

// codeHost reads one code host row and its token's name (never a value).
func (a *Admin) codeHost(ctx context.Context, where string, arg any) (integrations.CodeHost, error) {
	var h integrations.CodeHost
	var hc []byte
	var tok *string
	err := a.B.Pool.QueryRow(ctx, `SELECT h.id, h.name, h.module, h.web_url, h.api_url, h.bundled, h.host_config, t.name FROM ao.code_hosts h LEFT JOIN ao.secret_refs t ON t.id=h.token_ref_id WHERE h.removed_at IS NULL AND `+where, arg).
		Scan(&h.ID, &h.Name, &h.Module, &h.WebURL, &h.APIURL, &h.Bundled, &hc, &tok)
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(hc, &h.HostConfig); err != nil {
		return h, err
	}
	if tok != nil {
		h.Token = &integrations.Credential{Name: *tok}
	}
	return h, nil
}

// codeHostCall is POST /codehost/<name>/<verb> on the admin socket (design M3 §5.3): one host verb (host_check, repo_list, repo_create) of the code host's module, run as the broker in
// connector.CodeHostWork (a host is of no project), with the host's addresses as the module's config (host_config's url_key; web_url_key when it names one) and the
// host's bot token read from the vault for this call, handed to the
// module only as host_config's token_env. The hand-out is recorded (the name, never the value). repo_create takes the body {"name": ...}; the others take none.
func (a *Admin) codeHostCall(w http.ResponseWriter, r *http.Request) {
	name, verb := r.PathValue("name"), r.PathValue("verb")
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	var in map[string]any
	if verb == "repo_create" {
		var body struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &body) != nil || strings.TrimSpace(body.Name) == "" {
			http.Error(w, `repo_create needs the new repository's "name"`, http.StatusBadRequest)
			return
		}
		in = map[string]any{"name": body.Name}
	}
	out, status, err := a.runCodeHostVerb(r.Context(), name, verb, in)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

func (a *Admin) runCodeHostVerb(ctx context.Context, name, verb string, in map[string]any) ([]byte, int, error) {
	if verb != "host_check" && verb != "repo_list" && verb != "repo_create" {
		return nil, http.StatusBadRequest, fmt.Errorf("%q is not a verb of a code host (host_check, repo_list, repo_create)", verb)
	}
	if a.Connectors == nil {
		return nil, http.StatusServiceUnavailable, errors.New("this broker has no connectors configured (AO_CONNECTOR_DIR)")
	}
	h, err := a.codeHost(ctx, `h.name=$1`, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, http.StatusNotFound, fmt.Errorf("there is no code host %q", name)
	} else if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("the code host %s cannot be read: %v", name, shorten(err))
	}
	if h.Token == nil {
		return nil, http.StatusConflict, fmt.Errorf("the code host %s has no bot token yet", name)
	}
	cfg := map[string]any{h.HostConfig.URLKey: h.APIURL, connlimit.Key: codeHostSeconds}
	if h.HostConfig.WebURLKey != "" {
		cfg[h.HostConfig.WebURLKey] = h.WebURL
	}
	secrets, status, err := a.connectorSecrets(ctx, "", map[string]string{h.HostConfig.TokenEnv: h.Token.Name}, "code host "+name+" ("+verb+")")
	if err != nil {
		return nil, status, err
	}
	out, err := a.Connectors.Run(ctx, h.Module, connector.CodeHostWork, verb, in, cfg, secrets)
	if err != nil {
		return nil, providerStatus(err), err
	}
	return out, 0, nil
}

// webhookURL is where a code host on this box delivers: the broker's webhook listener (AO_WEBHOOK_ADDR) and WebhookPath; "" = no listener.
func (a *Admin) webhookURL() string {
	if a.WebhookAddr == "" {
		return ""
	}
	return "http://" + a.WebhookAddr + WebhookPath
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// codeHostWebhook is POST /codehost-webhook/<project> (design M3 §5.1): the project's repository's hook to this broker's webhook listener, made or kept by its code host's
// module (the webhook verb) with the project's effective connector config and token, and the webhook secret handed as WEBHOOK_SECRET. The secret is the broker's own entry
// (services/forgejo-webhook#secret), made here, random, when the vault holds none; it is never answered. Refused in words (and the project stays poll-only) when the project
// is on no code host, the module makes no webhook, the broker has no listener, or the host is not on this box while the listener is loopback only.
func (a *Admin) codeHostWebhook(w http.ResponseWriter, r *http.Request) {
	out, status, err := a.runWebhook(r.Context(), r.PathValue("project"))
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

func (a *Admin) runWebhook(ctx context.Context, slug string) ([]byte, int, error) {
	pc, status, err := a.projectConnector(ctx, slug)
	if err != nil {
		return nil, status, err
	}
	if pc.host == "" {
		return nil, http.StatusConflict, fmt.Errorf("the connector of %s is configured by hand, not on a code host: its webhook is the owner's to make", slug)
	}
	hook := a.webhookURL()
	if hook == "" {
		return nil, http.StatusConflict, errors.New("this broker has no webhook listener (AO_WEBHOOK_ADDR is not set)")
	}
	h, err := a.codeHost(ctx, `h.name=$1`, pc.host)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("the code host %s cannot be read: %v", pc.host, shorten(err))
	}
	lh, _, _ := net.SplitHostPort(a.WebhookAddr)
	if u, err := url.Parse(h.APIURL); err != nil || loopback(lh) && !loopback(u.Hostname()) {
		return nil, http.StatusConflict, fmt.Errorf("the code host %s is not on this box, and the webhook listener answers on this box's loopback only (%s)", h.Name, a.WebhookAddr)
	}
	if a.B.Vault == nil || a.Writer == nil {
		return nil, http.StatusServiceUnavailable, errors.New("the broker has no vault writer for the webhook secret")
	}
	mount := a.mount()
	secret, err := a.B.Vault.Read(ctx, mount, webhookPath, webhookField)
	if errors.Is(err, secrets.ErrNotFound) {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		secret = hex.EncodeToString(b)
		if _, err := secrets.SetField(ctx, a.B.Vault, a.Writer, mount, webhookPath, webhookField, secret); err != nil {
			return nil, http.StatusBadGateway, fmt.Errorf("the webhook secret was not made: %v", shorten(err))
		}
		a.B.Vault.Forget(mount, webhookPath)
		var actor int64
		a.B.Pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1`).Scan(&actor)
		a.B.Pool.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, summary) VALUES ($1,'secret','secret.written',$2)`, actor,
			"the code host webhook secret "+mount+"/"+webhookPath+" was made by the broker for the webhook of "+slug+" (value not recorded)")
	} else if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("the webhook secret cannot be read: %v", shorten(err))
	}
	named := map[string]string{}
	for k, v := range pc.named {
		named[k] = v
	}
	sec, status, err := a.connectorSecrets(ctx, slug, named, "the webhook of "+slug)
	if err != nil {
		return nil, status, err
	}
	if sec == nil {
		sec = map[string]string{}
	}
	sec["WEBHOOK_SECRET"] = secret
	cfg := map[string]any{}
	for k, v := range pc.cfg {
		cfg[k] = v
	}
	cfg[connlimit.Key] = codeHostSeconds
	out, err := a.Connectors.Run(ctx, pc.name, slug, "webhook", map[string]any{"url": hook}, cfg, sec)
	if err != nil {
		return nil, providerStatus(err), err
	}
	return out, 0, nil
}

func (a *Admin) mount() string {
	if a.Mount != "" {
		return a.Mount
	}
	return "agent_orchestrator"
}

// HostCall asks the broker for one host verb of the code host's module (POST /codehost/<name>/<verb>).
func (c AdminClient) HostCall(ctx context.Context, host, verb string, in map[string]any) ([]byte, error) {
	if in == nil {
		in = map[string]any{}
	}
	return c.postFor(ctx, "/codehost/"+url.PathEscape(host)+"/"+url.PathEscape(verb), in, (codeHostSeconds+15)*time.Second)
}

// CodeHostWebhook asks the broker to make or keep the project's webhook (POST /codehost-webhook/<project>).
func (c AdminClient) CodeHostWebhook(ctx context.Context, project string) ([]byte, error) {
	return c.postFor(ctx, "/codehost-webhook/"+url.PathEscape(project), map[string]any{}, (codeHostSeconds+15)*time.Second)
}

// CodeHostBroker is the broker's admin socket as the code hosts service's broker (pkg/service/integrations CodeHostBroker).
type CodeHostBroker struct{ C AdminClient }

// CodeHostModules is the installed code-profile connectors that name host_config and offer host_check.
func (b CodeHostBroker) CodeHostModules(ctx context.Context) ([]integrations.CodeHostModule, error) {
	all, err := b.C.Installed(ctx)
	if err != nil {
		return nil, err
	}
	var out []integrations.CodeHostModule
	for _, o := range all {
		if o.Err != "" && o.Manifest.ProfileName() == "code" {
			out = append(out, integrations.CodeHostModule{Name: o.Name, Err: o.Err})
			continue
		}
		if o.Manifest.ProfileName() != "code" || o.Manifest.HostConfig == nil || !o.Manifest.Offers("host_check") {
			continue
		}
		out = append(out, integrations.CodeHostModule{Name: o.Name, HostConfig: *o.Manifest.HostConfig, Verbs: o.Manifest.Verbs, Test: o.Manifest.Test})
	}
	return out, nil
}

// HostCall is one host verb of the code host's module; a refusal keeps the broker's words, which never carry the token.
func (b CodeHostBroker) HostCall(ctx context.Context, host, verb string, in map[string]any) ([]byte, error) {
	out, err := b.C.HostCall(ctx, host, verb, in)
	return out, brokerWords(err)
}

// ProjectCall is one verb of the project's connector (POST /connector/<project>/<verb>).
func (b CodeHostBroker) ProjectCall(ctx context.Context, slug, verb string, in map[string]any) ([]byte, error) {
	out, err := b.C.Call(ctx, slug, verb, in)
	return out, brokerWords(err)
}

// Webhook makes or keeps the project's webhook.
func (b CodeHostBroker) Webhook(ctx context.Context, slug string) ([]byte, error) {
	out, err := b.C.CodeHostWebhook(ctx, slug)
	return out, brokerWords(err)
}

// brokerWords is the broker's refusal as its own text (the admin error's body: words the broker wrote, which name the host and the call, never a secret's value).
func brokerWords(err error) error {
	var ae *AdminError
	if errors.As(err, &ae) {
		return errors.New(strings.TrimSpace(ae.Body))
	}
	return err
}
