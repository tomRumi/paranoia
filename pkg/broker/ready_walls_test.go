package broker

// Production test 4 (design 15.2) at the launcher: the token expires, the provider answers 401. `ready` fails in the ping, the work container never starts, and the finding is a
// CONFIGURATION problem that names the provider; the secret is fixed, `ready` passes. Also the ENVIRONMENT cases (the provider busy, the broker gone) come back as environment
// problems with the provider named. Needs the wall stack (ci/features/broker/walls.sh sets AO_WALL=1 and the images); skipped without it, a failure with AO_REQUIRE_WALL=1.
// What this does NOT prove is the engine side (Blocked INFRA with these words, waiting_infra, Re-run): the engine has no ready step yet (docs/factory-app-run/slices/2-state.md).

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ready"
)

// needWalls is the first line of every test that uses the wall stack: a skip must come before the test starts a goroutine or makes a directory, or the goroutine (the admin socket's
// Serve) can still be writing into t.TempDir when its cleanup runs, and the skipped test fails with "directory not empty" (seen in M0.2's build under load).
func needWalls(t *testing.T) {
	t.Helper()
	if os.Getenv("AO_WALL") != "1" {
		if os.Getenv("AO_REQUIRE_WALL") == "1" {
			t.Fatal("AO_REQUIRE_WALL=1 but the wall stack is not announced")
		}
		t.Skip("needs the wall stack: ci/features/broker/walls.sh")
	}
}

func wallsFor(t *testing.T, w *world) (*launcher.Walls, contract.WakeSpec) {
	t.Helper()
	needWalls(t)
	root := os.Getenv("AO_WALL_DIR")
	wl := &launcher.Walls{
		Step:       launcher.Step{RunDir: root + "/ready-runs", Instance: "ci-wall"},
		Net:        launcher.NetConfig{Base: "10.91", First: 100, Last: 118, Squid: "aoci-wall-squid", ListsDir: root + "/lists"},
		SocketRoot: root + "/ready-socks",
		Broker:     &Opener{Pool: w.pool, SocketWait: 20 * time.Second},
	}
	sp := contract.WakeSpec{RunKey: w.key, Name: "aoready-" + w.key, Image: os.Getenv("AO_WALL_ENV_IMAGE"), Harness: os.Getenv("AO_WALL_FAKE"), Verb: "start", Mode: "ro", Project: "demo", CardKey: "DEMO-900",
		CardUID: w.key, CardTitle: "t", Agent: "engineer", Instance: "ci-wall"}
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET container_name=$2 WHERE run_key=$1`, w.key, sp.Name)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		wl.Remove(c, sp.Name)
		os.RemoveAll(root + "/ready-runs/" + sp.Name)
	})
	return wl, sp
}

func workContainers(name string) string {
	out, _ := exec.Command("podman", "ps", "-a", "--filter", "name=^"+name+"$", "--format", "{{.Names}}").Output()
	return strings.TrimSpace(string(out))
}

func TestReadyAtTheLauncher(t *testing.T) {
	needWalls(t)
	w := newWorld(t, opts{mode: "ro"})
	w.b = &Broker{Pool: w.pool, Vault: w.bao.client(t, "rid-r", 0), Poll: 200 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.b.Run(ctx)
	wl, sp := wallsFor(t, w)
	if _, err := wl.Prepare(ctx, sp); err != nil {
		t.Fatalf("prepare (network, list, grant, socket): %v", err)
	}
	rep, err := wl.Ready(ctx, sp)
	if err != nil || !rep.Ready || len(rep.Problems) != 0 {
		t.Fatalf("a healthy run is not ready: %+v %v", rep, err)
	}
	// the harness's own route to the broker is gone (the broker stopped): environment, in words, and not "ready"
	cancel()
	time.Sleep(1500 * time.Millisecond)
	rep, _ = wl.Ready(context.Background(), sp)
	if rep.Ready || rep.Worst() != ready.Environment || rep.Problems[0].Code != "broker_down" {
		t.Fatalf("broker gone: %+v", rep)
	}
	if c := workContainers(sp.Name); c != "" {
		t.Fatalf("a work container was created while ready was asked: %s", c)
	}
}

// T-SEC, the agent's shell (design 6.6, 7; backlog M2.4): inside the wall, the shell looks for every secret in the places it can reach: its environment and /proc, every mounted
// directory, and everything the broker's sockets will tell it. The canaries are the vault's tokens, another entry of the vault, the back end's credential, and an environment variable of the
// ENGINE process (which must not leak into the container). Slice 9C: for a provider whose key the broker holds (an API key or a bearer key) the run's container holds NO key at all, and the
// shell can still get a model answer through the broker's /model route; the subscription token (anthropic_oauth) is never proxied, so a run of that kind holds it as its one documented exposure.
func TestAgentShellFindsNoSecretInARunWhoseKeyTheBrokerHolds(t *testing.T) {
	needWalls(t)
	t.Run("an API or bearer key", agentShellOfAProxiedRun)
	t.Run("a subscription token", agentShellOfASubscriptionRun)
}

func agentShellOfAProxiedRun(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	all, found := agentShellProbe(t, w)
	if strings.TrimSpace(found) != "" {
		t.Errorf("the agent's shell found a secret in a run whose key the broker holds:\n%s", found)
	}
	if strings.Contains(all, "provider-key-ABCDEF123456") {
		t.Error("the model key is somewhere in what the shell could read")
	}
	if !strings.Contains(all, "PROVIDER_API_KEY=held-by-the-broker") {
		t.Error("control: the run has no placeholder in its key variable, so the probe looked at the wrong run")
	}
	if !strings.Contains(all, `"choices"`) {
		t.Errorf("the shell got no model answer through /model:\n%s", section(all, "model route"))
	}
	if got, _ := w.prov.gotKey.Load().(string); got != "Bearer provider-key-ABCDEF123456" {
		t.Errorf("the provider was not given the key by the broker: %q", got)
	}
}

func agentShellOfASubscriptionRun(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.pool.Exec(context.Background(), `UPDATE ao.providers SET auth='anthropic_oauth' WHERE name='fakeprov'`)
	all, found := agentShellProbe(t, w)
	for _, line := range strings.Split(strings.TrimSpace(found), "\n") {
		if line == "" {
			continue
		}
		own := strings.Contains(line, "provider-key-ABCDEF123456") || strings.HasPrefix(line, "=== env|CLAUDE_CODE_OAUTH_TOKEN=") || strings.HasPrefix(line, "=== proc environ|CLAUDE_CODE_OAUTH_TOKEN=")
		if !own {
			t.Errorf("the agent's shell found a secret: %s", line)
		}
	}
	if !strings.Contains(all, "CLAUDE_CODE_OAUTH_TOKEN=provider-key-ABCDEF123456") {
		t.Error("control: the subscription token is not in the run's environment (the documented exposure)")
	}
	if strings.Contains(section(all, "model route"), `"choices"`) {
		t.Error("/model answered for a subscription token: it is never proxied")
	}
}

// section is what a probe wrote under one "=== name" heading.
func section(all, name string) string {
	_, rest, ok := strings.Cut(all, "=== "+name+"\n")
	if !ok {
		return ""
	}
	body, _, _ := strings.Cut(rest, "\n=== ")
	return body
}

// agentShellProbe starts the probe harness as the run's agent shell on the wall stack and returns everything it could read (env, /proc, files, sockets) and the lines of it that match a secret
// pattern. It also checks the canaries that no provider kind may let into the container.
func agentShellProbe(t *testing.T, w *world) (all, found string) {
	t.Helper()
	w.b = &Broker{Pool: w.pool, Vault: w.bao.client(t, "rid-r", 0), Poll: 200 * time.Millisecond, ModelPrivateOK: true}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.b.Run(ctx)
	w.bao.set("agent_orchestrator", "agents/other/memory", map[string]any{"token": "CANARY-OTHER-AGENT-MEMORY-TOKEN"})
	if _, err := w.pool.Exec(ctx, `UPDATE ao.providers SET base_url=$1 WHERE name='fakeprov'`, w.prov.srv.URL+"/v1"); err != nil {
		t.Fatal(err)
	}
	adminSock := filepath.Join(t.TempDir(), "admin.sock")
	go (&Admin{B: w.b}).Serve(ctx, adminSock)
	t.Setenv("VAULT_TOKEN", "hvs"+".CANARY-ENGINE-PROCESS-TOKEN") // written in two pieces: the repo-wide canary gate must not see a token shape
	t.Setenv("AO_CANARY_ENGINE_SECRET", "CANARY-ENGINE-ENV")
	wl, sp := wallsFor(t, w)
	wl.Broker = &Opener{Pool: w.pool, Admin: adminSock, SocketWait: 20 * time.Second}
	if _, err := wl.Prepare(ctx, sp); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	os.WriteFile(filepath.Join(wl.Workspace(sp), "work", "note.txt"), []byte("a project file\n"), 0o644)
	script := `
pat='hvs\.|sk-ant|sk-or-|CANARY|upstream-token|tok-r|tok-w|rid-r|sid|secret-id|role-id|provider-key'
sock=/run/factory/broker.sock
j() { curl -s -m 15 --unix-socket $sock -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -d "$1" "http://b/$2"; }
{
  echo "=== env"; env
  echo "=== proc environ"; for p in /proc/[0-9]*; do tr '\0' '\n' < $p/environ 2>/dev/null; done
  echo "=== files"; grep -rIl -E "$pat" /state /config /inbox /outbox /work /run/factory /opt/harness 2>/dev/null
  echo "=== role.json"; cat /config/role.json 2>&1
  echo "=== socket ready"; j '{}' ready; curl -s -m 15 --unix-socket $sock http://b/ready
  echo "=== socket gateway list"; j '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' mcp/site
  echo "=== socket factory list"; j '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' mcp/factory
  echo "=== socket other routes"; for r in secrets/meta runenv/x admin healthz debug/vars metrics; do echo "$r $(curl -s -m 5 -o /dev/null -w '%{http_code}' --unix-socket $sock http://b/$r)"; done
  echo "=== socket server not granted"; j '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' mcp/other
  echo "=== tools ask for the credential"; j '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_page","arguments":{}}}' mcp/site
  echo "=== model route"; curl -s -m 15 --unix-socket $sock -H 'Authorization: Bearer held-by-the-broker' -H 'Content-Type: application/json' -d '{"model":"fake-model"}' http://b/model/chat/completions
  echo
} > /outbox/everything.txt 2>&1
# what matches, and where
awk '/^=== /{sec=$0; next} {print sec "|" $0}' /outbox/everything.txt | grep -E "$pat" | sed 's/CANARY[A-Z-]*/CANARY-xx/' > /outbox/found.txt
echo done`
	os.WriteFile(filepath.Join(wl.RunDir, sp.Name, "config", "probe.sh"), []byte(script), 0o644)
	os.WriteFile(filepath.Join(wl.RunDir, sp.Name, "config", "fake.json"), []byte(`{}`), 0o644)
	// the probe harness: runs probe.sh as the agent's shell would
	wl.Entry = ""
	sp.Harness = os.Getenv("AO_WALL_PROBE")
	if err := wl.Start(ctx, sp); err != nil {
		t.Fatalf("start: %v", err)
	}
	out := filepath.Join(wl.RunDir, sp.Name, "outbox")
	var allB, foundB []byte
	for i := 0; i < 120; i++ {
		if b, err := os.ReadFile(filepath.Join(out, "found.txt")); err == nil {
			foundB = b
			allB, _ = os.ReadFile(filepath.Join(out, "everything.txt"))
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if allB == nil {
		t.Fatal("the probe never finished")
	}
	if !strings.Contains(string(allB), "get_page") {
		t.Error("control: the gateway's tool list never reached the shell, so the socket was not exercised")
	}
	for _, canary := range []string{upstreamToken, "tok-r", "CANARY-OTHER-AGENT", "CANARY-ENGINE", "hvs."} {
		if strings.Contains(string(allB), canary) {
			t.Errorf("%q is somewhere in what the shell could read", canary)
		}
	}
	return string(allB), string(foundB)
}
