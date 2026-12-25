package integrations_test

// Neither the token of a sign-in nor the pasted code can be read afterwards, anywhere but the token in the vault. Real here: the pages, the database, the broker's write
// of the vault (against a stand-in vault) and the sign-in's container box (against a stand-in podman that keeps every argument list).

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	realbroker "agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/secrets"
	svc "agent_orchestrator/pkg/service/integrations"
)

// kept collects what was said: every log line or every page answer.
type kept struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (k *kept) Write(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.b.Write(p)
}

func (k *kept) String() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.b.String()
}

type keepAnswers struct{ to *kept }

func (k keepAnswers) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Header.Write(k.to)
	k.to.Write(body)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, err
}

type walledBox struct{ *launcher.SignInBox }

func (b walledBox) Start(ctx context.Context, name string, by int64, hosts, env, argv []string) (svc.SignInProcess, error) {
	p, err := b.SignInBox.Start(ctx, name, by, hosts, env, argv)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// standInVault is OpenBao for the broker: it keeps what is written and refuses writes while fail is set.
type standInVault struct {
	mu      sync.Mutex
	written string
	fail    bool
}

func (v *standInVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case r.URL.Path == "/v1/auth/approle/login":
		io.WriteString(w, `{"auth":{"client_token":"t","lease_duration":3600}}`)
	case r.Method == "GET":
		w.WriteHeader(404)
	case v.fail:
		w.WriteHeader(500)
	default:
		b, _ := io.ReadAll(r.Body)
		v.written += string(b)
		io.WriteString(w, `{"data":{"version":1}}`)
	}
}

// realBroker is the broker's admin socket over the stand-in vault, as the app writes a key in production.
func realBroker(t *testing.T, s *provSite, vault *standInVault) svc.Providers {
	srv := httptest.NewServer(vault)
	t.Cleanup(srv.Close)
	dir, err := os.MkdirTemp("", "ao") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	role := secrets.Role{RoleIDFile: filepath.Join(dir, "role"), SecretIDFile: filepath.Join(dir, "secret")}
	os.WriteFile(role.RoleIDFile, []byte("role"), 0o600)
	os.WriteFile(role.SecretIDFile, []byte("secret"), 0o600)
	admin := s.admin(&secrets.Client{Addr: srv.URL, Role: role, CacheTTL: -1})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sock := filepath.Join(dir, "admin.sock")
	go admin.Serve(ctx, sock)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
	}
	return svc.Providers{Vault: realbroker.CredentialVault{C: realbroker.AdminClient{Sock: sock}}}
}

// standInBox is the real sign-in box over ci/fake/podman-signin.sh; calls in dir holds each call's arguments, NUL after each and \x01 after the call.
func standInBox(t *testing.T) (box svc.SignInBox, dir string) {
	dir = t.TempDir()
	fake, err := filepath.Abs("../../../ci/fake/podman-signin.sh")
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "podman")
	script := "#!/bin/sh\n{ printf '%s\\0' \"$@\"; printf '\\1'; } >>" + dir + "/calls\nFAKE_PODMAN_DIR=" + dir + " exec " + fake + " \"$@\"\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	walls := &launcher.Walls{Step: launcher.Step{Podman: stub, Instance: "test"}, Net: launcher.NetConfig{Base: "10.90", First: 7, Last: 9, Squid: "ao-squid", ListsDir: dir},
		Never: func(context.Context) ([]string, error) { return nil, nil }}
	return walledBox{&launcher.SignInBox{Walls: walls, Image: "img:1", Harness: func(context.Context) (string, error) { return dir, nil }}}, dir
}

func TestNoSignInSecretCanBeReadAfterwards(t *testing.T) {
	const code = "good#CODE-q7Xk2PzR9d"
	token := "sk-an" + "t-oat01-" + strings.Repeat("stand-in-", 8) // what the stand-in program prints
	offerSignIn(t)
	s := newProvSite(t)
	logs, answers, vault := &kept{}, &kept{}, &standInVault{}
	old := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(old) })
	log.Print("the log is being kept")
	s.provs.Vault = realBroker(t, s, vault).Vault
	box, dir := standInBox(t)
	s.signins.Box = box
	c := s.login(t, "boss")
	c.Transport = keepAnswers{answers}

	// signIn starts one, pastes the codes and waits until the page or its redirect holds want
	signIn := func(start url.Values, want string, codes ...string) {
		t.Helper()
		status, body, loc := s.send(t, c, "POST", "/integrations/signin", start, true)
		if status != 303 {
			t.Fatalf("start: %d %s", status, body)
		}
		until := func(want string) {
			t.Helper()
			var page, to string
			for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if _, page, to = s.send(t, c, "GET", loc, nil, true); strings.Contains(page+to, want) {
					return
				}
			}
			t.Fatalf("never %q: %s %s", want, to, page)
		}
		send := signInPart(loc, "/code") + query(loc)
		for i, pasted := range codes {
			until(`id="signin-code"`)
			s.send(t, c, "POST", send, url.Values{"code": {pasted + " and a space"}}, true) // a refusal must not repeat it
			if status, body, _ := s.send(t, c, "POST", send, url.Values{"code": {pasted}}, true); status != 303 {
				t.Fatalf("code %d: %d %s", i, status, body)
			}
			if i < len(codes)-1 {
				until("did not accept that code")
			}
		}
		until(want)
		s.get(t, c, "/integrations/providers")
	}
	add := url.Values{"module": {"claude"}, "name": {""}}
	change := url.Values{"module": {"claude"}, "name": {"claude-max"}, "change": {"1"}}

	signIn(add, "?done=signedin", "wrong-"+code, code) // success, after a code Claude refuses
	s.get(t, c, "/integrations/providers/claude-max")
	s.get(t, c, "/integrations/providers/claude-max/key")
	if !strings.Contains(vault.written, token) {
		t.Fatal("the token did not reach the vault, so this test proves nothing")
	}
	os.WriteFile(filepath.Join(dir, "refuse-proof"), nil, 0o600)
	signIn(change, `id="signin-outcome"`, code) // Claude refuses the token
	os.Remove(filepath.Join(dir, "refuse-proof"))
	vault.mu.Lock()
	vault.fail = true
	vault.mu.Unlock()
	signIn(change, `id="signin-outcome"`, code) // the vault refuses the write

	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	runs := 0
	for _, call := range strings.Split(string(calls), "\x01") {
		if args := strings.Split(call, "\x00"); args[0] == "run" {
			runs++
			if !strings.Contains(call, "\x00--log-driver\x00none\x00") {
				t.Errorf("a sign-in container with a log of its own: %q", args)
			}
		}
	}
	if runs != 6 { // a login and a question for each of the three
		t.Errorf("%d containers were started", runs)
	}
	db := s.rows()
	for _, want := range []string{"signed in; Claude answered with this token.", "ended with no token saved by it: "} {
		if !strings.Contains(db, want) {
			t.Errorf("the history lacks %q", want)
		}
	}
	searched := map[string]string{"a page answer": answers.String(), "the app's or the broker's log": logs.String(), "the database": db, "a podman call": string(calls)}
	for where, known := range map[string]string{"a page answer": "claude-max", "the app's or the broker's log": "the log is being kept", "the database": "claude-max", "a podman call": "setup-token"} {
		if !strings.Contains(searched[where], known) {
			t.Fatalf("%s was not collected: no %q in it", where, known)
		}
	}
	for what, secret := range map[string]string{"the token": token, "the code": code, "the code's last 6 characters": code[len(code)-6:]} {
		for where, text := range searched {
			if i := strings.Index(text, secret); i >= 0 {
				t.Errorf("%s is in %s: …%q…", what, where, text[max(0, i-120):i])
			}
		}
	}
}
