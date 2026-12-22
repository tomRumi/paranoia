package broker

// Connecting an oauth_refresh tool server (slice 9B): the owner's browser goes to the provider's authorization page and comes back with a code; the broker, which alone can read the
// client id and secret, builds the page's address and trades the code, and writes the refresh token it gets into the credential's vault entry through the writer role. The app sees the
// address, never a client secret or a token; the pasted-token fallback goes the same way in.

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

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/secrets"
)

type oauthServerRow struct {
	Name, AuthURL, Scopes string
	Ref                   SecretRef // the refresh_token field of the credential
}

// oauthServer reads the server's row; one that is not an oauth_refresh server is refused in words.
func (b *Broker) oauthServer(ctx context.Context, name string) (oauthServerRow, error) {
	r := oauthServerRow{Name: name}
	var path, scheme string
	err := b.Pool.QueryRow(ctx, `SELECT m.auth_scheme, m.oauth_auth_url, m.oauth_scopes, sr.name, sr.bao_path, sr.bao_field, sr.kind FROM ao.mcp_servers m JOIN ao.secret_refs sr ON sr.id=m.rw_secret_ref_id
		WHERE m.name=$1 AND m.removed_at IS NULL`, name).Scan(&scheme, &r.AuthURL, &r.Scopes, &r.Ref.Name, &path, &r.Ref.Field, &r.Ref.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errNoServer
	}
	if err != nil {
		return r, err
	}
	if scheme != integrations.SignInOAuthRefresh {
		return r, contract.Refuse(422, "The tool server %s does not sign in with an OAuth refresh token.", name)
	}
	if r.Ref.Kind != string(integrations.ClassBroker) {
		return r, contract.Refuse(422, "The credential of %s is not a Broker login.", name)
	}
	if r.Ref.Mount, r.Ref.Path, err = splitPath(path); err != nil {
		return r, err
	}
	return r, nil
}

// oauthConfig is the client the credential's entry describes, for a redirect address.
func (b *Broker) oauthConfig(ctx context.Context, r oauthServerRow, redirect string) (*oauth2.Config, error) {
	if b.Vault == nil {
		return nil, errors.New("the broker has no vault")
	}
	get := func(f string) (string, error) {
		v, err := b.Vault.Read(ctx, r.Ref.Mount, r.Ref.Path, f)
		if err != nil || v == "" {
			return "", contract.Refuse(422, "The credential of %s has no %s yet: fill the credential's field first (Integrations, Credentials).", r.Name, f)
		}
		return v, nil
	}
	var c oauth2.Config
	var err error
	if c.Endpoint.TokenURL, err = get(oauthURLField); err != nil {
		return nil, err
	}
	if c.ClientID, err = get(oauthIDField); err != nil {
		return nil, err
	}
	if c.ClientSecret, err = get(oauthSecretField); err != nil {
		return nil, err
	}
	c.Endpoint.AuthURL, c.Endpoint.AuthStyle, c.RedirectURL, c.Scopes = r.AuthURL, oauth2.AuthStyleInParams, redirect, strings.Fields(strings.ReplaceAll(r.Scopes, ",", " "))
	return &c, nil
}

// OAuthAuthURL is the provider's authorization page for the server, with the owner's state and a PKCE challenge; the verifier comes back to be kept and given to OAuthExchange.
func (b *Broker) OAuthAuthURL(ctx context.Context, server, redirect, state string) (authURL, verifier string, err error) {
	r, err := b.oauthServer(ctx, server)
	if err != nil {
		return "", "", err
	}
	if r.AuthURL == "" {
		return "", "", contract.Refuse(422, "Set the authorization URL of %s on its page, then connect.", server)
	}
	c, err := b.oauthConfig(ctx, r, redirect)
	if err != nil {
		return "", "", err
	}
	verifier = oauth2.GenerateVerifier()
	return c.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"), oauth2.S256ChallengeOption(verifier)), verifier, nil
}

// OAuthExchange trades the code the provider sent back and saves the refresh token it answers with. Nothing of the answer is returned.
func (b *Broker) OAuthExchange(ctx context.Context, by int64, server, redirect, code, verifier string) error {
	r, err := b.oauthServer(ctx, server)
	if err != nil {
		return err
	}
	c, err := b.oauthConfig(ctx, r, redirect)
	if err != nil {
		return err
	}
	if err := b.checkTokenURL(ctx, server, c.Endpoint.TokenURL); err != nil {
		return err
	}
	hc := &http.Client{Transport: upstreamTransport(b.UpstreamTLS), Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tok, err := c.Exchange(context.WithValue(ctx, oauth2.HTTPClient, hc), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return contract.Refuse(502, "%s", oauthWords(server, err).Error())
	}
	if tok.RefreshToken == "" {
		return contract.Refuse(502, "The provider answered with no refresh token for %s; it needs offline access (and, at some providers, a new consent) to give one.", server)
	}
	return b.saveRefreshToken(ctx, by, r, tok.RefreshToken, "connected with the provider's authorization page")
}

// OAuthStore saves a refresh token the owner pasted: the same write and history as OAuthExchange.
func (b *Broker) OAuthStore(ctx context.Context, by int64, server, token string) error {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 4096 || strings.ContainsAny(token, " \t\r\n\x00") {
		return contract.Refuse(422, "The refresh token is one line of at most 4096 characters, with no spaces.")
	}
	r, err := b.oauthServer(ctx, server)
	if err != nil {
		return err
	}
	return b.saveRefreshToken(ctx, by, r, token, "refresh token pasted")
}

func (b *Broker) saveRefreshToken(ctx context.Context, by int64, r oauthServerRow, token, how string) error {
	if b.Writer == nil || b.Vault == nil {
		return errors.New("the broker has no write role for the vault")
	}
	if _, err := secrets.SetField(ctx, b.Vault, b.Writer, r.Ref.Mount, r.Ref.Path, OAuthRefreshField, token); err != nil {
		return contract.Refuse(502, "The refresh token was not saved to the vault: %s", shorten(err))
	}
	b.oauth.forget(&r.Ref) // the next call trades the new token
	if _, err := b.Pool.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, summary) VALUES ($1,'secret','credential.connected',$2)`, by,
		fmt.Sprintf("credential %s connected for the tool server %s (%s; value not recorded)", r.Ref.Name, r.Name, how)); err != nil {
		return fmt.Errorf("the refresh token was saved but the history row was not: %s", shorten(err))
	}
	return nil
}

// The admin verbs: POST /oauth/<server>/authurl, /exchange and /store. A refusal of the contract is the broker's answer in words with its status.

func (a *Admin) oauthVerb(w http.ResponseWriter, r *http.Request) {
	var in struct {
		By       int64  `json:"by"`
		Redirect string `json:"redirect_uri"`
		State    string `json:"state"`
		Code     string `json:"code"`
		Verifier string `json:"verifier"`
		Token    string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		http.Error(w, "unreadable request", http.StatusBadRequest)
		return
	}
	server, ctx := r.PathValue("server"), r.Context()
	var err error
	out := map[string]string{}
	switch r.PathValue("verb") {
	case "authurl":
		out["url"], out["verifier"], err = a.B.OAuthAuthURL(ctx, server, in.Redirect, in.State)
	case "exchange":
		err = a.B.OAuthExchange(ctx, in.By, server, in.Redirect, in.Code, in.Verifier)
	case "store":
		err = a.B.OAuthStore(ctx, in.By, server, in.Token)
	default:
		http.NotFound(w, r)
		return
	}
	var ref contract.Refusal
	switch {
	case errors.Is(err, errNoServer):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, shorten(err), http.StatusInternalServerError)
	default:
		json.NewEncoder(w).Encode(out)
	}
}

// OAuthConnect is the broker's admin socket as the Tool servers service's OAuth connector (pkg/service/integrations OAuthBroker).
type OAuthConnect struct{ C AdminClient }

func (o OAuthConnect) call(ctx context.Context, server, verb string, in map[string]any) (map[string]string, error) {
	b, err := o.C.postFor(ctx, "/oauth/"+url.PathEscape(server)+"/"+verb, in, 60*time.Second)
	if err != nil {
		var ae *AdminError
		if errors.As(err, &ae) && (ae.Status < 500 || ae.Status == http.StatusBadGateway) {
			return nil, contract.Refuse(ae.Status, "%s", ae.Body)
		}
		return nil, contract.Refuse(http.StatusBadGateway, "The broker did not answer.")
	}
	var out map[string]string
	json.Unmarshal(b, &out)
	return out, nil
}

func (o OAuthConnect) AuthURL(ctx context.Context, server, redirect, state string) (string, string, error) {
	out, err := o.call(ctx, server, "authurl", map[string]any{"redirect_uri": redirect, "state": state})
	return out["url"], out["verifier"], err
}

func (o OAuthConnect) Exchange(ctx context.Context, by int64, server, redirect, code, verifier string) error {
	_, err := o.call(ctx, server, "exchange", map[string]any{"by": by, "redirect_uri": redirect, "code": code, "verifier": verifier})
	return err
}

func (o OAuthConnect) Store(ctx context.Context, by int64, server, token string) error {
	_, err := o.call(ctx, server, "store", map[string]any{"by": by, "token": token})
	return err
}
