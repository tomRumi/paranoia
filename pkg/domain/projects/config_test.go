package projects

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/integrations"
)

var wpLike = integrations.InstalledConnector{Name: "wp-like", Verbs: []string{"manifest"}, ConfigKeys: []string{"site_url", "volatile_patterns"},
	ConfigDefaults: map[string]any{"volatile_patterns": []any{"nonce=[a-f0-9]+"}}}

func TestConfigRefusesWhatTheConnectorDoesNotDeclare(t *testing.T) {
	_, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"command": "x"})
	if err == nil || !strings.Contains(err.Error(), `does not declare the config key "command"`) {
		t.Fatalf("an undeclared key: %v", err)
	}
}

// Only the owner's overrides are stored; a default is shown, never copied; an empty field takes the override away.
func TestConfigStoresOverridesOnly(t *testing.T) {
	cfg, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": "https://x.example.test/", "volatile_patterns": "", "timeout_seconds": "120"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg["volatile_patterns"]; ok || cfg["site_url"] != "https://x.example.test/" || cfg["timeout_seconds"] != 120 {
		t.Fatalf("stored: %v", cfg)
	}
	cfg, err = ApplyConfig(cfg, wpLike, map[string]string{"volatile_patterns": `["a=1"]`, "site_url": ""})
	if err != nil || cfg["site_url"] != nil || len(cfg["volatile_patterns"].([]any)) != 1 {
		t.Fatalf("override, and removal: %v %v", cfg, err)
	}
}

// The config names settings, never a path or a command.
func TestConfigRefusesPathsAndCommands(t *testing.T) {
	for _, v := range []string{"/etc/passwd", "../x", "./run.sh", "~/x", "a; rm -rf x", "$(id)", "a|b", "`id`", "a\nb"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": v}); err == nil || !strings.Contains(err.Error(), "looks like a path or a command") {
			t.Errorf("%q was accepted: %v", v, err)
		}
	}
	if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"volatile_patterns": `["nonce=[a-f0-9]+", "a=1"]`}); err != nil {
		t.Errorf("a list of patterns is data: %v", err)
	}
	for _, v := range []string{`["ok", "/etc/x"]`, `[["../x"]]`, `[{"a": "$(id)"}]`, `["file:///etc/passwd"]`, `["-rf"]`, `[".."]`, `["a/.."]`, `["a/../b"]`} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"volatile_patterns": v}); err == nil {
			t.Errorf("%s was accepted: a list or object is judged value by value", v)
		}
	}
	for _, v := range []string{"file:///etc/passwd", "FILE:x", "-x", "..", "a/..", "a/../b", "https://x.example.test/../y"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": v}); err == nil {
			t.Errorf("%q was accepted", v)
		}
	}
	for _, v := range []string{"https://x.example.test/?a=1&b=(2)&c=$d", "http://localhost:8080/a..b"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": v}); err != nil {
			t.Errorf("an address with & ( $ was refused: %q %v", v, err)
		}
	}
	for _, v := range []string{"http:///etc/passwd", "HTTP:/etc/passwd", "ftp://x/y", "gopher://x/y", "javascript:alert(1)", "https:///x", "ssh://host/x"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": v}); err == nil || !strings.Contains(err.Error(), "looks like a path or a command") {
			t.Errorf("a schemed value that is not an http(s) address with a host was accepted: %q %v", v, err)
		}
	}
	for _, v := range []string{"ssh://h/a%zzb", "ssh://h:x/y", "ssh://git@h:org/repo.git", "ftp://h/%zz", "gopher://h/%", "ftp://h h/x", "ssh://h/x\x01", "http:///etc/passwd%zz",
		"http:///etc/passwd\x01", "git@host:org/repo.git", "host:path/x", "ext::sh -c id", "fd::3", "C:\\x", "http://h/;id", "http://h/`id`", "http://h/x|id", "http://h/a b",
		"\x00/etc", "a\u200b/etc", "x -oProxyCommand=y", "git@host:repo.git", "x@h:", "a /etc/passwd", "a ~root", "a ../x", " /etc/passwd"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": v}); err == nil {
			t.Errorf("a remote, a scheme path or a hidden character was accepted: %q", v)
		}
	}
	if _, err := ApplyConfig(map[string]any{"site_url": "/etc/passwd"}, wpLike, map[string]string{"volatile_patterns": `"x"`}); err == nil {
		t.Errorf("a stored path was carried forward by a save of another key")
	}
	for _, v := range []string{"example.com", "10:30", "HTTPS://x.example.test/a", "a plain name", "localhost:3000", "a:b", "owner/repo", "release/1.0", "a - b", "http://user@h.example/x?a=1&b=(2)"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"site_url": v}); err != nil {
			t.Errorf("a plain value was refused: %q %v", v, err)
		}
	}
	for _, v := range []string{`{"/etc/passwd": "x"}`, `{"ok": {"../x": "y"}}`, `[{"$(id)": "x"}]`, `{"ftp://x/y": "x"}`} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"volatile_patterns": v}); err == nil {
			t.Errorf("%s was accepted: the keys of an object are judged like its values", v)
		}
	}
	if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"volatile_patterns": `{"name": "x", "a b": 1}`}); err != nil {
		t.Errorf("plain object keys are data: %v", err)
	}
	if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"volatile_patterns": `"/etc/x"`}); err == nil {
		t.Errorf("a scalar path in a JSON key was accepted")
	}
	for _, v := range []string{"abc", "0", "-1"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"timeout_seconds": v}); err == nil {
			t.Errorf("timeout %q accepted", v)
		}
	}
}

func TestSecretsAreNamesOnly(t *testing.T) {
	cfg, err := ApplyConfig(map[string]any{"site_url": "u"}, wpLike, map[string]string{"secrets": "SITE_USER=a-site-user\nSITE_PASS=a-site-password"})
	if err != nil || cfg["secrets"].(map[string]any)["SITE_USER"] != "a-site-user" || cfg["site_url"] != "u" {
		t.Fatalf("%v %v", cfg, err)
	}
	for _, v := range []string{"lower=x", "A=/abs", "A=../x", "A=Two Words", "noequals", "A=a;b"} {
		if _, err := ApplyConfig(map[string]any{}, wpLike, map[string]string{"secrets": v}); err == nil {
			t.Errorf("secret line %q accepted", v)
		}
	}
}

// A posted field equal to what the page showed is no edit (so a save of the page as rendered does not ask the broker); any other is.
func TestCfgEditedIsTheDifferenceFromWhatTheStoredConfigShows(t *testing.T) {
	stored := []byte(`{"site_url":"https://x.example.test/","timeout_seconds":120,"volatile_patterns":["a"],"secrets":{"B":"b-secret","A":"a-secret"}}`)
	same := map[string]string{"site_url": "https://x.example.test/", "timeout_seconds": "120", "volatile_patterns": `["a"]`, "other": "", "secrets": "A=a-secret\r\nB=b-secret\n"}
	if CfgEdited(stored, same) {
		t.Errorf("the page as rendered is no edit")
	}
	for k, v := range map[string]string{"site_url": "https://y.example.test/", "timeout_seconds": "", "other": "new", "secrets": "A=a-secret"} {
		f := map[string]string{}
		for a, b := range same {
			f[a] = b
		}
		f[k] = v
		if !CfgEdited(stored, f) {
			t.Errorf("%s=%q is an edit", k, v)
		}
	}
}

// A stored key the connector's manifest no longer declares (e.g. the retired required_workflows) cannot be shown, so saving the form drops it; declared keys and the form's own (secrets, timeout) stay.
func TestConfigDropsAKeyTheConnectorNoLongerReads(t *testing.T) {
	cfg, err := ApplyConfig(map[string]any{"gone_key": []any{"x"}, "secrets": map[string]any{"A": "p"}, "timeout_seconds": 60, "site_url": "https://x.example.test"}, wpLike, map[string]string{"site_url": "https://y.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := cfg["gone_key"]; has || cfg["site_url"] != "https://y.example.test" || cfg["secrets"] == nil || cfg["timeout_seconds"] == nil {
		t.Fatalf("config after save: %v", cfg)
	}
}
