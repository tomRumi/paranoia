package connector

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/connlimit"
)

// TestContract is the contract test every project's connector must pass (design 4.6; ci/connector-contract runs it). By default it runs on the fake connector, every verb. For a
// project's connector: AO_CONTRACT_EXE is the executable, AO_CONTRACT_CONFIG its connector_config (JSON; secrets as environment variables of the test run, named in
// AO_CONTRACT_SECRETS, a comma-separated list of variable names to pass on). The verbs that change the outside world (restore, publish) run only when AO_CONTRACT_DESTRUCTIVE=1, which
// the fake gets by default: a contract test of a real site's connector never publishes by accident.
func TestContract(t *testing.T) {
	exe, cfg, destructive := os.Getenv("AO_CONTRACT_EXE"), map[string]any{}, os.Getenv("AO_CONTRACT_DESTRUCTIVE") == "1"
	// AO_CONTRACT_READONLY=1 (project connectors only): the read verbs alone, manifest, check, verify of a made-up point, effect_check of an unused key; nothing is written to the outside system
	readOnly := os.Getenv("AO_CONTRACT_READONLY") == "1" && os.Getenv("AO_CONTRACT_EXE") != ""
	if exe == "" {
		exe, destructive = fakeExe, true
	}
	if c := os.Getenv("AO_CONTRACT_CONFIG"); c != "" {
		if err := json.Unmarshal([]byte(c), &cfg); err != nil {
			t.Fatalf("AO_CONTRACT_CONFIG: %v", err)
		}
	}
	secrets := map[string]string{}
	for _, n := range strings.Split(os.Getenv("AO_CONTRACT_SECRETS"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			secrets[n] = os.Getenv(n)
		}
	}
	checkContract(t, exe, cfg, secrets, destructive, readOnly)
}

// checkContract is the contract test of one connector, whatever its profile: the manifest and health of every connector, then the verbs of its profile (the site verbs below,
// the code verbs in contractCode).
func checkContract(t *testing.T, exe string, cfg map[string]any, secrets map[string]string, destructive, readOnly bool) {
	root := t.TempDir()
	os.Chmod(root, 0o755)
	os.MkdirAll(filepath.Join(root, "contract"), 0o755)
	// the executable goes in as "connector", with the files beside it (a connector may call a helper script of its own, as install-connectors.sh installs the whole folder)
	entries, err := os.ReadDir(filepath.Dir(exe))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		name := e.Name()
		if name == filepath.Base(exe) {
			name = "connector"
		}
		os.WriteFile(filepath.Join(root, "contract", name), b, 0o755)
	}
	// the limit is the project's own (connlimit.Key in its config); AO_CONTRACT_TIMEOUT (a Go duration) overrides it for a run against a slow real site: a snapshot or a restore takes minutes
	if d, err := time.ParseDuration(os.Getenv("AO_CONTRACT_TIMEOUT")); err == nil && d > 0 {
		cfg = withLimit(cfg, d)
	} else if _, ok := cfg[connlimit.Key]; !ok {
		cfg = withLimit(cfg, 90*time.Second)
	}
	r := &Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
	call := func(verb string, in map[string]any) map[string]any {
		t.Helper()
		out, err := r.Run(context.Background(), "contract", "contract", verb, in, cfg, secrets)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		var m map[string]any
		json.Unmarshal(out, &m)
		return m
	}
	var mf Manifest
	out, err := r.Run(context.Background(), "contract", "contract", "manifest", nil, cfg, secrets)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	json.Unmarshal(out, &mf)
	if !mf.Offers("manifest") {
		t.Error("the manifest does not list itself")
	}
	t.Logf("offers %v, publish_is_noop %v", mf.Verbs, mf.PublishIsNoop)
	if !mf.Offers("health") {
		t.Error("every connector must offer health: the product asks it around each change, and a connector without it is refused, not skipped (design 4.6)")
	} else {
		raw, err := r.Run(context.Background(), "contract", "contract", "health", map[string]any{"touched": []string{}}, cfg, secrets)
		if err != nil {
			t.Fatalf("health: %v", err)
		}
		h, err := ParseHealth(raw)
		if err != nil || h.Bad() {
			t.Errorf("health of the target in its starting state: %s (%v)", raw, err)
		}
		if again, _ := r.Run(context.Background(), "contract", "contract", "health", nil, cfg, secrets); true {
			if h2, _ := ParseHealth(again); h2.Bad() != h.Bad() || len(Broke(h, h2)) > 0 {
				t.Errorf("health changed between two asks with nothing in between: %s then %s", raw, again)
			}
		}
	}
	if mf.Offers("check") {
		if m := call("check", nil); m["ok"] != true {
			t.Errorf("check does not pass for this config: %v", m["problems"])
		}
	}
	if readOnly && mf.Offers("verify") {
		if v := call("verify", map[string]any{"id": "no-such-point-readonly"}); v["verified"] == true {
			t.Errorf("verify says yes to a point nobody took")
		}
	}
	if mf.Offers("restore_point") && !readOnly {
		if !mf.Offers("verify") {
			t.Error("a connector that takes restore points must offer verify: an unverified point stops the work")
		}
		key := "restore:contract:card:" + time.Now().Format("150405.000") + ":p1:n3"
		in := map[string]any{"key": key, "card": "CONTRACT-1"}
		rp := call("restore_point", in)
		id, _ := rp["id"].(string)
		if again := call("restore_point", in); again["id"] != id {
			t.Errorf("asking for a restore point twice with one key gave %v and %v: it must not take two", id, again["id"])
		}
		if mf.Offers("verify") {
			if v := call("verify", map[string]any{"id": id}); v["verified"] != true {
				t.Errorf("the point it just took does not verify: %v", v)
			}
			if v := call("verify", map[string]any{"id": "no-such-point-" + id}); v["verified"] == true {
				t.Errorf("verify says yes to a point nobody took")
			}
		}
		if destructive && mf.Offers("restore") {
			if x := call("restore", map[string]any{"id": id}); x["ok"] != true {
				t.Errorf("restore of the point it just took: %v", x)
			}
			if x := call("restore", map[string]any{"id": "no-such-point-" + id}); x["ok"] == true {
				t.Errorf("restore says ok for a point nobody took")
			}
		}
	}
	if mf.Offers("effect_check") {
		key := "card:contract:" + time.Now().Format("150405.000") + ":p1:g1:publish"
		if e := call("effect_check", map[string]any{"key": key}); e["state"] == "applied" {
			t.Errorf("effect_check says a publish with a key nobody used was applied")
		}
		if destructive && mf.Offers("publish") {
			in := map[string]any{"key": key, "card": "CONTRACT-1", "ref": "contract"}
			if p := call("publish", in); p["ok"] != true {
				t.Fatalf("publish: %v", p)
			}
			if e := call("effect_check", map[string]any{"key": key}); e["state"] != "applied" {
				t.Errorf("after the publish, effect_check says %v, not applied", e["state"])
			}
		}
	}
	if mf.ProfileName() == "code" {
		contractCode(t, call, mf, destructive && !readOnly)
	}
	// a verb the contract does not have exits non-zero (the runner never sends one; a person running the program by hand might)
	cmd := exec.Command(filepath.Join(root, "contract", "connector"), "no-such-verb")
	cmd.Stdin = strings.NewReader("{}")
	cmd.Dir = t.TempDir()
	if cmd.Run() == nil {
		t.Error("an unknown verb exits 0")
	}
}

// withLimit is cfg with the call limit set (a copy: the caller's map is not touched).
func withLimit(cfg map[string]any, d time.Duration) map[string]any {
	out := map[string]any{}
	for k, v := range cfg {
		out[k] = v
	}
	out[connlimit.Key] = d.Seconds()
	return out
}

// contractCode is the code profile's part (code.go): every code verb offered (the code host verbs are optional, HostVerbs); ci_status of a card nobody opened is none; with write, one card through branch_open and mr_open (each
// asked twice: one branch, one request), ci_status and merge. Validate already holds every answer to its shape and to R20 (merged and needs_owner only on a green CI of runs).
func contractCode(t *testing.T, call func(string, map[string]any) map[string]any, mf Manifest, write bool) {
	t.Helper()
	for _, v := range Profiles["code"] {
		if !mf.Offers(v) && !slices.Contains(HostVerbs, v) {
			t.Errorf("a code connector must offer %s: the engine takes a card through all of them", v)
		}
	}
	stamp := time.Now().Format("150405.000")
	if c := call("ci_status", map[string]any{"card": "CONTRACT-NOBODY-" + stamp}); c["state"] != CINone {
		t.Errorf("ci_status of a card nobody opened a request for: %v", c)
	}
	if !write {
		return
	}
	card := map[string]any{"card": "CONTRACT-" + stamp, "title": "contract test"}
	b1, b2 := call("branch_open", card), call("branch_open", card)
	if b1["branch"] != b2["branch"] || b1["sha"] != b2["sha"] || b2["created"] == true {
		t.Errorf("branch_open twice: %v then %v; it must make one branch", b1, b2)
	}
	m1, m2 := call("mr_open", card), call("mr_open", card)
	if m1["number"] != m2["number"] || m2["created"] == true {
		t.Errorf("mr_open twice: %v then %v; it must open one request", m1, m2)
	}
	if c := call("ci_status", card); c["state"] == CINone || c["url"] != m1["url"] {
		t.Errorf("ci_status of the card's open request: %v", c)
	}
	if m := call("merge", map[string]any{"card": card["card"], "sha": m1["sha"]}); m["url"] != m1["url"] {
		t.Errorf("merge answered for another request: %v", m)
	}
}
