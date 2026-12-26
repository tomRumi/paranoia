package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeExe = "../../seed/connectors/fake/connector"

// install copies the fake connector to Root/<slug>/connector the way ops/install-connectors.sh does (the test user stands in for root) and returns the runner.
func install(t *testing.T, slug string) *Runner {
	t.Helper()
	root := t.TempDir()
	os.Chmod(root, 0o755) // a temp directory is group-writable here; the contract's root is not
	dir := filepath.Join(root, slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(fakeExe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "connector"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	return &Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
}

func run(r *Runner, slug, verb string, in map[string]any, cfg map[string]any, sec map[string]string) (map[string]any, error) {
	out, err := r.Run(context.Background(), slug, slug, verb, in, cfg, sec)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if e := json.Unmarshal(out, &m); e != nil {
		return nil, e
	}
	return m, nil
}

// Every verb of the contract, on the fake connector, with the answer the contract says (design 4.6).
func TestEveryVerbOfTheContractRunsOnTheFake(t *testing.T) {
	r := install(t, "p1")
	m, err := run(r, "p1", "manifest", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vs, _ := json.Marshal(m["verbs"]); string(vs) != `["manifest","check","restore_point","verify","restore","publish","effect_check","health"]` {
		t.Fatalf("manifest verbs: %s", vs)
	}
	if m, err = run(r, "p1", "check", nil, nil, nil); err != nil || m["ok"] != true {
		t.Fatalf("check: %v %v", m, err)
	}
	rp, err := run(r, "p1", "restore_point", map[string]any{"key": "restore:p1:card:u1:p1:n3", "card": "P1-1"}, nil, nil)
	if err != nil || rp["id"] == "" || rp["id"] == nil {
		t.Fatalf("restore_point: %v %v", rp, err)
	}
	id := rp["id"].(string)
	if again, _ := run(r, "p1", "restore_point", map[string]any{"key": "restore:p1:card:u1:p1:n3", "card": "P1-1"}, nil, nil); again["id"] != id {
		t.Errorf("the same key took a second point: %v", again)
	}
	if v, err := run(r, "p1", "verify", map[string]any{"id": id}, nil, nil); err != nil || v["verified"] != true {
		t.Fatalf("verify: %v %v", v, err)
	}
	if v, _ := run(r, "p1", "verify", map[string]any{"id": "rp-nobody"}, nil, nil); v["verified"] != false {
		t.Errorf("verify said yes to a point nobody took: %v", v)
	}
	pk := map[string]any{"key": "card:u1:p1:g1:publish", "card": "P1-1", "ref": "u1"}
	if e, err := run(r, "p1", "effect_check", map[string]any{"key": "card:u1:p1:g1:publish"}, nil, nil); err != nil || e["state"] != "not_applied" {
		t.Fatalf("effect_check before: %v %v", e, err)
	}
	if p, err := run(r, "p1", "publish", pk, nil, nil); err != nil || p["ok"] != true {
		t.Fatalf("publish: %v %v", p, err)
	}
	if e, _ := run(r, "p1", "effect_check", map[string]any{"key": "card:u1:p1:g1:publish"}, nil, nil); e["state"] != "applied" {
		t.Errorf("effect_check after: %v", e)
	}
	if x, err := run(r, "p1", "restore", map[string]any{"id": id}, nil, nil); err != nil || x["ok"] != true {
		t.Fatalf("restore: %v %v", x, err)
	}
	if x, _ := run(r, "p1", "restore", map[string]any{"id": "rp-nobody"}, nil, nil); x["ok"] != false {
		t.Errorf("restore of a point nobody took said ok: %v", x)
	}
}

// The modes of the fake are what the engine's tests and T-PUB rely on: idempotent keeps the count at 1, naive does not, and the manifest tells the truth about effect_check.
func TestTheFakeModes(t *testing.T) {
	pk := map[string]any{"key": "k1", "card": "c", "ref": "u"}
	count := func(r *Runner, slug string) string {
		b, _ := exec.Command("sh", "-c", "cat "+filepath.Join(r.WorkRoot, slug, "state", "pub-*")).Output()
		return strings.TrimSpace(string(b))
	}
	for _, c := range []struct {
		mode, want string
	}{{"idempotent", "1 k1"}, {"naive", "2 k1"}} {
		r := install(t, "m1")
		cfg := map[string]any{"mode": c.mode}
		run(r, "m1", "publish", pk, cfg, nil)
		run(r, "m1", "publish", pk, cfg, nil)
		if got := count(r, "m1"); got != c.want {
			t.Errorf("mode %s: two publishes with one key left %q, want %q", c.mode, got, c.want)
		}
	}
	r := install(t, "m2")
	m, _ := run(r, "m2", "manifest", nil, map[string]any{"mode": "no_effect_check"}, nil)
	if vs, _ := json.Marshal(m["verbs"]); strings.Contains(string(vs), "effect_check") {
		t.Errorf("no_effect_check still offers effect_check: %s", vs)
	}
	if e, _ := run(r, "m2", "effect_check", map[string]any{"key": "k"}, map[string]any{"mode": "unknown"}, nil); e["state"] != "unknown" {
		t.Errorf("mode unknown: %v", e)
	}
	if m, _ := run(r, "m2", "manifest", nil, map[string]any{"publish_is_noop": true}, nil); m["publish_is_noop"] != true {
		t.Errorf("publish_is_noop is not declared: %v", m)
	}
}

// The runner refuses a bad request before any process starts, and an answer that breaks the contract is an error, never a half-read value.
func TestARequestOrAnAnswerThatBreaksTheContractIsRefused(t *testing.T) {
	r := install(t, "p2")
	for _, c := range []struct {
		verb string
		in   map[string]any
	}{{"restore_point", map[string]any{"card": "c"}}, {"verify", map[string]any{}}, {"restore", nil}, {"publish", map[string]any{"key": "k"}}, {"effect_check", map[string]any{"key": ""}}, {"nosuchverb", nil}} {
		_, err := run(r, "p2", c.verb, c.in, nil, nil)
		if !errors.Is(err, ErrRequest) {
			t.Errorf("%s %v: want a refusal of the request, got %v", c.verb, c.in, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.WorkRoot, "p2")); err == nil {
		t.Error("a refused request started the connector (its working directory exists)")
	}
	for _, f := range []string{"manifest:garbage", "manifest:incomplete", "check:garbage", "check:incomplete", "publish:incomplete", "effect_check:incomplete"} {
		verb, _, _ := strings.Cut(f, ":")
		in := map[string]any{"key": "k", "card": "c", "ref": "u"}
		if _, err := run(r, "p2", verb, in, map[string]any{"fault": f}, nil); err == nil || !errors.Is(err, ErrAnswer) {
			t.Errorf("%s: an answer that breaks the contract was accepted (%v)", f, err)
		}
	}
	if _, err := run(r, "p2", "check", nil, map[string]any{"fault": "check:exit"}, nil); err == nil || !strings.Contains(err.Error(), "told to fail") {
		t.Errorf("a non-zero exit must fail with the connector's own words: %v", err)
	}
	// an answer that is not the contract's JSON is refused in the connector's own words, as a failed exit is (what it printed, cut and with the secrets it was given hidden)
	if _, err := run(r, "p2", "health", nil, map[string]any{"fault": "health:garbage"}, nil); err == nil || !errors.Is(err, ErrAnswer) || !strings.Contains(err.Error(), "this is not json") {
		t.Errorf("a non-JSON answer must be refused with what the connector printed: %v", err)
	}
}

// A connector that hangs is killed at the timeout, with its children.
func TestAHangingConnectorIsKilledAtTheTimeout(t *testing.T) {
	r := install(t, "p3")
	t0 := time.Now()
	_, err := run(r, "p3", "check", nil, map[string]any{"fault": "check:hang", "timeout_seconds": 0.7}, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want a timeout, got %v", err)
	}
	if d := time.Since(t0); d > 8*time.Second {
		t.Errorf("the call took %v for a 0.7 s timeout (a busy server can cause this)", d)
	}
}

// Where the connector is run from: root-owned and not writable by anyone else, not a link. Each failing case has its control (the same call from a good install works).
func TestTheConnectorRunsOnlyFromARootOwnedPath(t *testing.T) {
	good := install(t, "p4")
	if _, err := run(good, "p4", "manifest", nil, nil, nil); err != nil {
		t.Fatalf("control: %v", err)
	}
	cases := map[string]func(r *Runner){
		"the file is group-writable":       func(r *Runner) { os.Chmod(filepath.Join(r.Root, "p4", "connector"), 0o775) },
		"the directory is world-writable":  func(r *Runner) { os.Chmod(filepath.Join(r.Root, "p4"), 0o777) },
		"the root is group-writable":       func(r *Runner) { os.Chmod(r.Root, 0o775) },
		"the owner is not the trusted one": func(r *Runner) { r.TrustUID = os.Getuid() + 1 },
		"the file is a link": func(r *Runner) {
			p := filepath.Join(r.Root, "p4", "connector")
			os.Rename(p, p+".real")
			os.Symlink("connector.real", p)
		},
		"the file is missing": func(r *Runner) { os.Remove(filepath.Join(r.Root, "p4", "connector")) },
	}
	for name, mutate := range cases {
		r := install(t, "p4")
		mutate(r)
		if _, err := run(r, "p4", "manifest", nil, nil, nil); !errors.Is(err, ErrNotInstalled) {
			t.Errorf("%s: want ErrNotInstalled, got %v", name, err)
		}
	}
	if _, err := run(good, "../p4", "manifest", nil, nil, nil); !errors.Is(err, ErrRequest) {
		t.Errorf("a slug that walks out of the root was not refused: %v", err)
	}
	if _, err := run(good, "other", "manifest", nil, nil, nil); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("another project's name found a connector: %v", err)
	}
}

// Secrets named in the config reach only the connector process, as env, and nothing else of the caller's environment does. A value it prints is taken out of what comes back.
func TestSecretsReachOnlyTheConnectorProcess(t *testing.T) {
	os.Setenv("AO_CANARY_BROKER_ENV", "canary-value-in-the-brokers-env")
	t.Cleanup(func() { os.Unsetenv("AO_CANARY_BROKER_ENV") })
	r := install(t, "p5")
	m, err := run(r, "p5", "check", nil, nil, map[string]string{"FAKE_TOKEN": "s3cret-token-0123456789"})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := m["detail"].(string)
	if !strings.Contains(d, "FAKE_TOKEN=23 chars") {
		t.Errorf("the connector did not get its secret: %q", d)
	}
	if strings.Contains(d, "AO_CANARY_BROKER_ENV") || strings.Contains(d, "AO_DSN") {
		t.Errorf("the caller's environment reached the connector: %q", d)
	}
	if m, _ = run(r, "p5", "check", nil, nil, nil); strings.Contains(m["detail"].(string), "FAKE_TOKEN") {
		t.Error("a call without secrets still had the token")
	}
	// the connector prints the value on both streams: neither the answer nor the error may carry it
	out, err := run(r, "p5", "check", nil, map[string]any{"fault": "check:leak"}, map[string]string{"FAKE_TOKEN": "s3cret-token-0123456789"})
	if err != nil || strings.Contains(out["detail"].(string), "s3cret-token") {
		t.Errorf("the value came back in the answer: %v %v", out, err)
	}
	_, err = run(r, "p5", "check", nil, map[string]any{"fault": "check:exit"}, map[string]string{"FAKE_TOKEN": "s3cret-token-0123456789"})
	if err != nil && strings.Contains(err.Error(), "s3cret-token") {
		t.Errorf("the value came back in the error: %v", err)
	}
	for _, bad := range []string{"PATH", "LD_PRELOAD", "lower", "1X", "A-B"} {
		if _, err := run(r, "p5", "check", nil, nil, map[string]string{bad: "value-value-value"}); !errors.Is(err, ErrRequest) {
			t.Errorf("env name %q was accepted: %v", bad, err)
		}
	}
}

// R6: the connector's own waits must fit inside the project's one limit, so the runner tells it what is left of the call (budget_seconds), and a guarded writing verb sees the budget shrink
// by the health look before it.
func TestTheConnectorIsToldWhatIsLeftOfItsLimit(t *testing.T) {
	r := install(t, "b1")
	cfg := map[string]any{"timeout_seconds": 30, "state_dir": t.TempDir()}
	if _, err := run(r, "b1", "restore_point", map[string]any{"key": "k", "card": "c"}, cfg, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(cfg["state_dir"].(string), "budget-restore_point"))
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if _, e := fmt.Sscanf(string(b), "%d", &n); e != nil || n < 1 || n > 30 {
		t.Fatalf("the connector must be told the seconds left of the 30 s limit (1..30), got %q", b)
	}
}

// R6: a cut call to a verb that changes the target is "unknown" in words (the server side may still run it); a cut look is just a timeout.
func TestACutWritingVerbIsUnknownNotFailed(t *testing.T) {
	r := install(t, "b2")
	for verb, want := range map[string]bool{"restore": true, "publish": true, "restore_point": true, "check": false, "effect_check": false} {
		in := map[string]any{"id": "x", "key": "k", "card": "c", "ref": "r"}
		_, err := run(r, "b2", verb, in, map[string]any{"fault": verb + ":hang", "timeout_seconds": 1.5, "state_dir": t.TempDir()}, nil)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("%s: want a timeout, got %v", verb, err)
		}
		if got := strings.Contains(err.Error(), "OUTCOME IS UNKNOWN"); got != want {
			t.Errorf("%s: says unknown = %v, want %v: %v", verb, got, want, err)
		}
	}
}

// fn-restore: a restore answer may say ran (carried out, its own check after it differs); it must then be a true/false, and ok stays required.
func TestARestoreAnswerMaySayItRan(t *testing.T) {
	for ans, ok := range map[string]bool{`{"ok":false,"ran":true,"detail":"x"}`: true, `{"ok":false}`: true, `{"ok":false,"ran":"yes"}`: false, `{"ran":true}`: false} {
		if err := Validate("restore", []byte(ans)); (err == nil) != ok {
			t.Errorf("Validate(restore, %s) = %v, want ok=%v", ans, err, ok)
		}
	}
}

// fn-restore: a manifest may give defaults for its config keys (config_defaults), and only for keys it declares.
func TestAManifestDefaultsOnlyItsOwnConfigKeys(t *testing.T) {
	for ans, ok := range map[string]bool{
		`{"verbs":["manifest"],"config_keys":["a"],"config_defaults":{"a":["x"]}}`: true,
		`{"verbs":["manifest"],"config_keys":["a"]}`:                               true,
		`{"verbs":["manifest"],"config_keys":["a"],"config_defaults":{"b":1}}`:     false,
		`{"verbs":["manifest"],"config_defaults":["a"]}`:                           false,
	} {
		if err := Validate("manifest", []byte(ans)); (err == nil) != ok {
			t.Errorf("Validate(manifest, %s) = %v, want ok=%v", ans, err, ok)
		}
	}
}

// A connector is installed under its NAME; the runner lists and runs only those that pass the ownership and no-symlink checks, whatever project asks.
func TestInstalledListsOnlyConnectorsThatPassTheChecks(t *testing.T) {
	r := install(t, "good")
	b, _ := os.ReadFile(fakeExe)
	// a second connector whose executable is a symlink to the first (a link is mode 0777 on Linux: refused by the same rule)
	os.MkdirAll(filepath.Join(r.Root, "linked"), 0o755)
	if err := os.Symlink(filepath.Join(r.Root, "good", "connector"), filepath.Join(r.Root, "linked", "connector")); err != nil {
		t.Fatal(err)
	}
	// a third that anyone in the group could change
	os.MkdirAll(filepath.Join(r.Root, "loose"), 0o755)
	os.WriteFile(filepath.Join(r.Root, "loose", "connector"), b, 0o775)
	os.Chmod(filepath.Join(r.Root, "loose", "connector"), 0o775)
	if got := strings.Join(r.Installed(), ","); got != "good" {
		t.Fatalf("installed: %q (the linked and the group-writable ones must not be offered)", got)
	}
	for _, name := range []string{"linked", "loose"} {
		if _, err := r.Run(context.Background(), name, "any-project", "manifest", nil, map[string]any{}, nil); !errors.Is(err, ErrNotInstalled) {
			t.Errorf("%s ran: %v", name, err)
		}
	}
	// one connector, two projects: each its own working directory
	for _, p := range []string{"alpha", "beta"} {
		if _, err := r.Run(context.Background(), "good", p, "manifest", nil, map[string]any{}, nil); err != nil {
			t.Fatalf("project %s: %v", p, err)
		}
		if _, err := os.Stat(filepath.Join(r.WorkRoot, p)); err != nil {
			t.Errorf("project %s has no working directory of its own", p)
		}
	}
	// not owned by the trusted user: refused and not listed
	other := &Runner{Root: r.Root, WorkRoot: r.WorkRoot, TrustUID: os.Getuid() + 1}
	if len(other.Installed()) != 0 {
		t.Errorf("a connector not owned by the trusted user is offered: %v", other.Installed())
	}
	if _, err := other.Run(context.Background(), "good", "alpha", "manifest", nil, map[string]any{}, nil); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("not owned by the trusted user: %v", err)
	}
}
