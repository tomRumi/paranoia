package broker

// Sign-in kind oauth_refresh (slice 9B): the broker trades a refresh token for an access token and presents that as the bearer. All four values (token_url, client_id, client_secret,
// refresh_token) are fields of ONE vault entry, the credential the tool server names by its refresh_token field; none of them ever reaches a run. golang.org/x/oauth2 does the exchange and
// keeps the access token until it expires; a refresh token the provider rotates is written back to the vault through the writer role, and a write that fails is an error of the call.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"agent_orchestrator/pkg/contract"

	"agent_orchestrator/pkg/secrets"
)

// The fields of an OAuth credential's vault entry.
const (
	OAuthRefreshField = "refresh_token" // the field the tool server names; the others are read from the same entry
	oauthURLField     = "token_url"
	oauthIDField      = "client_id"
	oauthSecretField  = "client_secret"
)

type oauthVault interface {
	Read(ctx context.Context, mount, path, field string) (string, error)
}

// oauthDeps is what an exchange needs from the broker: the vault to read, the way to write a field back, a check of the token endpoint's host, and the client that reaches it.
type oauthDeps struct {
	Vault oauthVault
	Save  func(ctx context.Context, mount, path, field, value string) error
	Check func(ctx context.Context, tokenURL string) error // nil: none
	Used  func(ctx context.Context) error                  // called before each trade of the refresh token (not for a kept access token); an error stops the trade; nil: none
	HTTP  *http.Client
}

// oauthTokens holds one entry per credential. Each entry has a lock of its own: the vault is read, the trade made and the rotated token saved inside it, so two calls on one credential
// never present the same refresh token to a provider that retires it at once, and a slow provider holds up its own credential only.
type oauthTokens struct {
	mu sync.Mutex
	m  map[string]*oauthEntry
}

type oauthEntry struct {
	mu      sync.Mutex
	cfgSig  string             // token url, client id and secret: a change of any of them starts the source again
	rt      string             // the refresh token the vault holds, as far as this entry knows
	pending string             // a rotated refresh token that is not in the vault yet (its write failed): the next trade presents it, and the write is tried again by the next call
	ts      oauth2.TokenSource // the access token and how to renew it; nil: none yet, or the back end refused it
	d       oauthDeps          // of the call that holds mu (the source reads them when it trades)
	ctx     context.Context
}

func oauthKey(ref *SecretRef) string { return ref.Mount + "/" + ref.Path }

func (o *oauthTokens) entry(ref *SecretRef) *oauthEntry {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]*oauthEntry{}
	}
	e := o.m[oauthKey(ref)]
	if e == nil {
		e = &oauthEntry{}
		o.m[oauthKey(ref)] = e
	}
	return e
}

// forget drops the cached access token of a credential (the back end refused it). A rotated refresh token that is not in the vault yet is kept: it is the live one.
func (o *oauthTokens) forget(ref *SecretRef) {
	e := o.entry(ref)
	e.mu.Lock()
	e.ts = nil
	e.mu.Unlock()
}

// trader renews the access token: it records the use, then trades the live refresh token (the rotated one when its save is outstanding).
type trader struct {
	e    *oauthEntry
	cfg  *oauth2.Config
	hctx context.Context
}

type usedError struct{ err error }

func (u usedError) Error() string { return u.err.Error() }

func (t trader) Token() (*oauth2.Token, error) {
	e := t.e
	if e.d.Used != nil {
		if err := e.d.Used(e.ctx); err != nil {
			return nil, usedError{err}
		}
	}
	cur := e.rt
	if e.pending != "" {
		cur = e.pending
	}
	return t.cfg.TokenSource(t.hctx, &oauth2.Token{RefreshToken: cur}).Token()
}

// token returns an access token for the credential whose refresh_token field ref names.
func (o *oauthTokens) token(ctx context.Context, d oauthDeps, ref *SecretRef) (string, error) {
	e := o.entry(ref)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.d, e.ctx = d, ctx
	var url, id, secret, rt string
	for _, f := range []struct {
		name string
		to   *string
	}{{oauthURLField, &url}, {oauthIDField, &id}, {oauthSecretField, &secret}, {OAuthRefreshField, &rt}} {
		v, err := d.Vault.Read(ctx, ref.Mount, ref.Path, f.name)
		if err != nil || v == "" {
			return "", fmt.Errorf("the OAuth credential %s has no usable field %s in the vault", ref.Name, f.name)
		}
		*f.to = v
	}
	if d.Check != nil {
		if err := d.Check(ctx, url); err != nil {
			return "", err
		}
	}
	sig := url + "\x00" + id + "\x00" + secret
	if rt != e.rt && rt != e.pending { // new, or the owner put another refresh token in the vault: it replaces what this entry held
		e.rt, e.pending, e.ts = rt, "", nil
	}
	if e.ts == nil || e.cfgSig != sig {
		cfg := &oauth2.Config{ClientID: id, ClientSecret: secret, Endpoint: oauth2.Endpoint{TokenURL: url, AuthStyle: oauth2.AuthStyleInParams}}
		// the source outlives this call, so its context is its own, never the call's
		hctx := context.WithValue(context.Background(), oauth2.HTTPClient, d.HTTP)
		e.cfgSig, e.ts = sig, oauth2.ReuseTokenSource(nil, trader{e: e, cfg: cfg, hctx: hctx})
	}
	tok, err := e.ts.Token()
	var ue usedError
	if errors.As(err, &ue) {
		return "", ue.err
	}
	if err != nil {
		return "", oauthWords(ref.Name, err)
	}
	if tok.RefreshToken != "" && tok.RefreshToken != e.rt && tok.RefreshToken != e.pending {
		e.pending = tok.RefreshToken
	}
	if e.pending != "" {
		if err := d.Save(ctx, ref.Mount, ref.Path, OAuthRefreshField, e.pending); err != nil {
			// The provider has retired the old refresh token at the trade, so the new one cannot be saved after the call: the call fails, the new token is held in memory, and the
			// next call (even after the access token is refused) presents it and tries the write again. Only a restart before then loses it, and the owner is told by this error
			// to connect again.
			return "", fmt.Errorf("the provider issued a new refresh token for %s and it could not be saved to the vault (%v); the call was not made, and if the broker restarts before the next call the credential must be connected again", ref.Name, err)
		}
		e.rt, e.pending = e.pending, ""
	}
	return tok.AccessToken, nil
}

// oauthWords is the failure of an exchange in words that never carry a token or a secret.
func oauthWords(name string, err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		code := re.ErrorCode
		if code == "" {
			code = "no error code"
		}
		return fmt.Errorf("the token endpoint refused the refresh token of %s (HTTP %d, %s)", name, re.Response.StatusCode, code)
	}
	return fmt.Errorf("the token endpoint of %s could not be reached or answered something that is not a token", name)
}

// oauthToken is the broker's use of oauthTokens: its vault, its writer role and the never list.
func (b *Broker) oauthToken(ctx context.Context, sg ServerGrant, run int64) (string, error) {
	d := oauthDeps{Vault: b.Vault, HTTP: &http.Client{Transport: upstreamTransport(b.UpstreamTLS), Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	d.Save = func(ctx context.Context, mount, path, field, value string) error {
		if b.Writer == nil {
			return errors.New("the broker has no write role for the vault")
		}
		_, err := secrets.SetField(ctx, b.Vault, b.Writer, mount, path, field, value)
		return err
	}
	d.Used = func(ctx context.Context) error {
		return b.noteUse(ctx, sg.Cred, run, "the refresh token traded for an access token")
	}
	d.Check = func(ctx context.Context, u string) error { return b.checkTokenURL(ctx, sg.Name, u) }
	return b.oauth.token(ctx, d, sg.Cred)
}

// checkTokenURL holds the token endpoint to https (the client secret and the refresh token travel to it) and to the never list. http is accepted only to this machine, and only where
// the broker is told so (Broker.OAuthLoopbackHTTP: a test's own provider).
func (b *Broker) checkTokenURL(ctx context.Context, server, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return contract.Refuse(422, "The token_url of %s is not an address.", server)
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && !(b.OAuthLoopbackHTTP && u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return contract.Refuse(422, "The token_url of %s must be an https:// address: the client secret and the refresh token are sent to it.", server)
	}
	if b.Pool != nil {
		return refuseNeverHost(ctx, b.Pool, server, raw)
	}
	return nil
}
