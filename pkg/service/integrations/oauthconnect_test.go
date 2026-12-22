package integrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
)

type oauthSpy struct {
	exchanged []string
	stored    []string
	fail      error
}

func (o *oauthSpy) AuthURL(_ context.Context, server, redirect, state string) (string, string, error) {
	return "https://provider.example/authorize?state=" + state, "verifier-" + server, nil
}

func (o *oauthSpy) Exchange(_ context.Context, by int64, server, redirect, code, verifier string) error {
	o.exchanged = append(o.exchanged, server+"|"+redirect+"|"+code+"|"+verifier)
	return o.fail
}

func (o *oauthSpy) Store(_ context.Context, by int64, server, token string) error {
	o.stored = append(o.stored, server+"|"+token)
	return nil
}

func oauthTools(t *testing.T) (*integrations.ToolServers, *oauthSpy, *time.Time) {
	_, svc, creds, _ := newTools(t)
	if _, err := creds.Declare(context.Background(), 1, domain.NewCredential{Name: "drive", Class: domain.ClassBroker, Fields: []string{"token_url", "client_id", "client_secret", "refresh_token"}}, nil); err != nil {
		t.Fatal(err)
	}
	ts := domain.ToolServer{Name: "drive", Transport: domain.TransportHTTP, URL: "https://api.example.com/mcp",
		Auth: domain.ToolAuth{Kind: domain.SignInOAuthRefresh, Cred: "credentials/drive/refresh_token", AuthURL: "https://provider.example/authorize"}}
	if err := svc.Save(context.Background(), 1, ts, true); err != nil {
		t.Fatal(err)
	}
	spy, now := &oauthSpy{}, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	svc.OAuth, svc.Now = spy, func() time.Time { return now }
	return svc, spy, &now
}

// The state of a connection is single use, expires after ten minutes, is the starting owner's and the starting browser's; every other callback trades nothing.
func TestAConnectionStateIsSingleUseExpiringAndTheOwnersAlone(t *testing.T) {
	ctx := context.Background()
	svc, spy, now := oauthTools(t)
	begin := func(user int64) string {
		t.Helper()
		u, state, err := svc.BeginConnect(ctx, user, "drive", "https://box.example/integrations/oauth/callback")
		if err != nil || !strings.Contains(u, "state="+state) || len(state) < 40 {
			t.Fatalf("BeginConnect: %q %q %v", u, state, err)
		}
		return state
	}
	refused := func(why string, err error) {
		t.Helper()
		if integrations.Code(err) != 400 {
			t.Errorf("%s: want a 400, got %v", why, err)
		}
	}
	st := begin(1)
	name, err := svc.FinishConnect(ctx, 1, st, st, "code-1")
	if err != nil || name != "drive" || len(spy.exchanged) != 1 || spy.exchanged[0] != "drive|https://box.example/integrations/oauth/callback|code-1|verifier-drive" {
		t.Fatalf("a good callback: %q %v %v", name, err, spy.exchanged)
	}
	_, err = svc.FinishConnect(ctx, 1, st, st, "code-2")
	refused("a replayed state", err)
	_, err = svc.FinishConnect(ctx, 1, "never-started", "never-started", "c")
	refused("a state that was never started", err)
	st = begin(1)
	_, err = svc.FinishConnect(ctx, 2, st, st, "c")
	refused("another owner", err)
	st = begin(1)
	_, err = svc.FinishConnect(ctx, 1, st, "another-browsers", "c")
	refused("another browser", err)
	st = begin(1)
	*now = now.Add(integrations.ConnectWindow + time.Second)
	_, err = svc.FinishConnect(ctx, 1, st, st, "c")
	refused("a state older than ten minutes", err)
	st = begin(1)
	*now = now.Add(integrations.ConnectWindow - time.Second)
	if _, err = svc.FinishConnect(ctx, 1, st, st, "c"); err != nil {
		t.Errorf("a state just inside the window: %v", err)
	}
	if len(spy.exchanged) != 2 {
		t.Fatalf("only the two good callbacks may trade: %v", spy.exchanged)
	}
	// a failed trade still uses the state up, and the server is named so its page can say why
	spy.fail = errors.New("the provider said no")
	st = begin(1)
	if name, err = svc.FinishConnect(ctx, 1, st, st, "c"); err == nil || name != "drive" {
		t.Fatalf("a failed trade: %q %v", name, err)
	}
	if _, err = svc.FinishConnect(ctx, 1, st, st, "c"); err == nil {
		t.Fatal("a state is usable again after a failed trade")
	}
}

func TestOnlyAnOAuthServerCanBeConnected(t *testing.T) {
	ctx := context.Background()
	svc, spy, _ := oauthTools(t)
	if _, _, err := svc.BeginConnect(ctx, 1, "nobody", "https://x/cb"); integrations.Code(err) != 404 {
		t.Errorf("an unknown server: %v", err)
	}
	if err := svc.PasteRefreshToken(ctx, 1, "nobody", "t"); integrations.Code(err) != 404 {
		t.Errorf("a paste to an unknown server: %v", err)
	}
	if err := svc.PasteRefreshToken(ctx, 1, "drive", "rt"); err != nil || len(spy.stored) != 1 || spy.stored[0] != "drive|rt" {
		t.Errorf("a paste: %v %v", err, spy.stored)
	}
	svc.OAuth = nil
	if _, _, err := svc.BeginConnect(ctx, 1, "drive", "https://x/cb"); integrations.Code(err) != 503 {
		t.Errorf("no broker: %v", err)
	}
}

// By type: a Broker login is accepted only by the OAuth refresh-token and SSH sign-ins, and those two take nothing else. The deputy-owner saves through this same service, so it cannot
// send a client secret or a private key to a server as a bearer token either.
func TestABrokerLoginIsOnlyForTheBrokersOwnSignIns(t *testing.T) {
	ctx := context.Background()
	_, svc, creds, _ := newTools(t)
	declare := func(name string, class domain.CredentialClass, fields ...string) {
		t.Helper()
		if _, err := creds.Declare(ctx, 1, domain.NewCredential{Name: name, Class: class, Fields: fields}, nil); err != nil {
			t.Fatal(err)
		}
	}
	declare("drive", domain.ClassBroker, "token_url", "client_id", "client_secret", "refresh_token")
	declare("ops-key", domain.ClassBroker, "private_key", "known_hosts")
	declare("drive-plain", domain.ClassTool, "token_url", "client_id", "client_secret", "refresh_token")
	declare("ops-plain", domain.ClassTool, "private_key", "known_hosts")
	declare("login", domain.ClassTool, "username", "password")
	srv := func(name, url string, a domain.ToolAuth) domain.ToolServer {
		return domain.ToolServer{Name: name, Transport: domain.TransportHTTP, URL: url, Auth: a}
	}
	refused := func(why string, ts domain.ToolServer, say string) {
		t.Helper()
		if err := svc.Save(ctx, 1, ts, true); integrations.Code(err) != 422 || !strings.Contains(err.Error(), say) {
			t.Errorf("%s: want a 422 saying %q, got %v", why, say, err)
		}
	}
	refused("a broker login as a bearer token", srv("a", "https://x.example/mcp", domain.ToolAuth{Kind: domain.SignInToken, Cred: "credentials/drive/client_secret"}), "broker's own")
	refused("a broker login as the password", srv("b", "https://x.example/mcp", domain.ToolAuth{Kind: domain.SignInBasic, Cred: "credentials/ops-key/known_hosts", User: "credentials/login/username"}), "Broker login")
	refused("a broker login as the user name", srv("c", "https://x.example/mcp", domain.ToolAuth{Kind: domain.SignInBasic, Cred: "credentials/login/password", User: "credentials/drive/client_id"}), "Broker login")
	declare("odd", domain.ClassBroker, "token")
	refused("a broker login of a harmless field name, as a bearer token", srv("f", "https://x.example/mcp", domain.ToolAuth{Kind: domain.SignInToken, Cred: "credentials/odd/token"}), "Broker login")
	refused("a tool credential for oauth", srv("d", "https://x.example/mcp", domain.ToolAuth{Kind: domain.SignInOAuthRefresh, Cred: "credentials/drive-plain/refresh_token"}), "not a Broker login")
	refused("a tool credential for ssh", srv("e", domain.BuiltinSSH, domain.ToolAuth{Kind: domain.SignInSSHKey, Cred: "credentials/ops-plain/private_key"}), "not a Broker login")
	if err := svc.Save(ctx, 1, srv("ok1", "https://x.example/mcp", domain.ToolAuth{Kind: domain.SignInOAuthRefresh, Cred: "credentials/drive/refresh_token"}), true); err != nil {
		t.Errorf("a broker login for oauth: %v", err)
	}
	if err := svc.Save(ctx, 1, srv("ok2", domain.BuiltinSSH, domain.ToolAuth{Kind: domain.SignInSSHKey, Cred: "credentials/ops-key/private_key"}), true); err != nil {
		t.Errorf("a broker login for ssh: %v", err)
	}
}
