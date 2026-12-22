package integrations

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// OAuthBroker is the broker's part of connecting an oauth_refresh tool server (broker.OAuthConnect): it alone reads the client id and secret and writes the refresh token. It never
// returns a token or a secret; AuthURL returns the provider's page and the PKCE verifier to keep until the code comes back.
type OAuthBroker interface {
	AuthURL(ctx context.Context, server, redirectURI, state string) (authURL, verifier string, err error)
	Exchange(ctx context.Context, by int64, server, redirectURI, code, verifier string) error
	Store(ctx context.Context, by int64, server, token string) error
}

// ConnectWindow is how long the owner has to come back from the provider: a state older than this is refused.
const ConnectWindow = 10 * time.Minute

// connecting is one connection that has been started and not finished.
type connecting struct {
	server, redirect, verifier string
	user                       int64
	expires                    time.Time
}

// connectStates holds the started connections by state. A state is single use (taken when looked up, whatever the outcome), expires, and is the owner's alone.
type connectStates struct {
	mu sync.Mutex
	m  map[string]connecting
}

func (c *connectStates) put(state string, v connecting, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]connecting{}
	}
	for k, x := range c.m {
		if now.After(x.expires) {
			delete(c.m, k)
		}
	}
	c.m[state] = v
}

func (c *connectStates) take(state string) (connecting, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[state]
	delete(c.m, state)
	return v, ok
}

func (s *ToolServers) oauthServer(ctx context.Context, name string) (integrations.ToolServer, error) {
	if s.OAuth == nil {
		return integrations.ToolServer{}, contract.Refuse(503, "This instance has no broker, so a server cannot be connected here.")
	}
	ts, err := s.Get(ctx, name)
	if err != nil {
		return ts, contract.Refuse(404, "There is no tool server named %q.", name)
	}
	if ts.Auth.Kind != integrations.SignInOAuthRefresh {
		return ts, contract.Refuse(422, "%s does not sign in with an OAuth refresh token.", name)
	}
	return ts, nil
}

// BeginConnect starts the owner's connection of an oauth_refresh server: it returns the provider's authorization address, and the state to keep in the owner's browser until the provider
// sends it back. redirectURI is this app's callback address, as the provider must have it registered.
func (s *ToolServers) BeginConnect(ctx context.Context, user int64, name, redirectURI string) (authURL, state string, err error) {
	if _, err := s.oauthServer(ctx, name); err != nil {
		return "", "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	state = base64.RawURLEncoding.EncodeToString(raw)
	authURL, verifier, err := s.OAuth.AuthURL(ctx, name, redirectURI, state)
	if err != nil {
		return "", "", err
	}
	s.connects.put(state, connecting{server: name, redirect: redirectURI, verifier: verifier, user: user, expires: s.now().Add(ConnectWindow)}, s.now())
	return authURL, state, nil
}

// FinishConnect completes a connection: the state the provider sent back must be one that was started, by this owner, in this browser (browserState is what the browser kept), not used
// before and not older than ConnectWindow. The code is then traded and the refresh token saved by the broker. It returns the server's name once the state was good (also with an error of the exchange).
func (s *ToolServers) FinishConnect(ctx context.Context, user int64, state, browserState, code string) (string, error) {
	bad := contract.Refuse(400, "This connection was not started here, was started by someone else, has expired or was used already. Start it again with Connect.")
	c, ok := s.connects.take(state)
	switch {
	case !ok, c.user != user, s.now().After(c.expires), subtle.ConstantTimeCompare([]byte(state), []byte(browserState)) != 1:
		return "", bad
	case code == "":
		return "", contract.Refuse(400, "The provider sent no code.")
	}
	if _, err := s.oauthServer(ctx, c.server); err != nil {
		return c.server, err
	}
	return c.server, s.OAuth.Exchange(ctx, user, c.server, c.redirect, code, c.verifier)
}

// PasteRefreshToken saves a refresh token the owner pasted: the broker's same write and history as a connection.
func (s *ToolServers) PasteRefreshToken(ctx context.Context, by int64, name, token string) error {
	if _, err := s.oauthServer(ctx, name); err != nil {
		return err
	}
	return s.OAuth.Store(ctx, by, name, token)
}
