package projects

// A project's connector config (design 4.6): the keys its manifest declares, the timeout, and the NAMES of the secrets it is handed. Only the owner's overrides are stored; a
// connector applies its own config_defaults for every key the project does not name.

import (
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

var (
	secretEnvRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	secretNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,100}$`) // the broker's rule for a secret's name (pkg/broker admin.go)
	shellish     = regexp.MustCompile("[;|&`$()<>\\\\\\n\\r]")
)

// SecretsKey is the config key that names the secrets the connector is handed.
const SecretsKey = "secrets"

// plainText refuses a value that names a path or a command: a config value is data the connector reads, never something to run or open. It walks lists and objects, so a value
// is judged wherever it sits. It cannot know what a key means: the connector validates its own keys (what it accepts for site_url, a pattern, a name); this is the product's fence
// that nothing here can be turned into an absolute or traversing path, a remote or a command, whatever the connector does with it. A relative name (owner/repo, release/1.0) is
// data: it has the shape of a relative path and cannot be told from one. An http(s) address with a host may hold '&', '(' or '$', but no ';', '|', '`', '<', '>', '\\' or space.
func plainText(key string, v any) error {
	switch x := v.(type) {
	case string:
		if !plainString(x) {
			return contract.Refuse(422, "The value of %q looks like a path or a command. A connector's config holds settings only: a site address, a number, a name.", key)
		}
	case []any:
		for _, e := range x {
			if err := plainText(key, e); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range x {
			if !plainString(k) {
				return contract.Refuse(422, "The value of %q looks like a path or a command. A connector's config holds settings only: a site address, a number, a name.", key)
			}
			if err := plainText(key, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func plainString(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) { // \n, \x00, \x01, zero-width and bidi marks: never in a setting, and they hide what the value is
			return false
		}
	}
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return false
		}
	}
	if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return !strings.ContainsAny(s, "\\;|`<> ")
	}
	if w := strings.Fields(s); len(w) > 1 || (len(w) == 1 && w[0] != s) { // a value split into words is judged word by word: "a /etc/passwd", " ../x", "x -oProxyCommand=y"
		for _, x := range w {
			if !plainString(x) {
				return false
			}
		}
		return true
	}
	// Judged on the raw string, so a value url.Parse cannot read is refused, not let through: anything else with a '/' or '\' after its first ':' is a scheme path or a remote
	// (ftp://h/x, http:///etc/passwd, git@h:org/x.git, C:/x), as is user@host:x, and '::' is a git transport (ext::cmd, fd::3). "localhost:3000", "a:b" and "10:30" stay
	// data; "host:repo" has the same shape as host:port and cannot be refused here: a connector that runs git on a value validates it as its own key.
	if i := strings.IndexByte(s, ':'); i >= 0 && (strings.ContainsAny(s[i:], "/\\") || strings.HasPrefix(s[i:], "::") || strings.Contains(s[:i], "@")) { // user@host: is an scp remote
		return false
	}
	l := strings.ToLower(s)
	return !(strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || (len(s) > 1 && s[0] == '-') || s == "." || strings.HasPrefix(s, "./") || strings.HasPrefix(l, "file:") || shellish.MatchString(s))
}

// ApplyConfig returns base with the owner's posted fields applied (by config key). A key the connector does not declare is refused; an empty value removes the override.
func ApplyConfig(base map[string]any, e integrations.InstalledConnector, posted map[string]string) (map[string]any, error) {
	allowed := map[string]bool{SecretsKey: true, connlimit.Key: true}
	for _, k := range e.ConfigKeys {
		allowed[k] = true
	}
	var keys []string
	for k := range posted {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]any{}
	for k, v := range base {
		if allowed[k] { // a stored key the connector no longer declares cannot be shown in the form, so saving drops it
			out[k] = v
		}
	}
	for _, k := range keys {
		if !allowed[k] {
			return nil, contract.Refuse(422, "The connector %q does not declare the config key %q; nothing was saved.", e.Name, k)
		}
		raw := strings.TrimSpace(posted[k])
		if k == SecretsKey {
			m, err := parseSecrets(raw)
			if err != nil {
				return nil, err
			}
			if len(m) == 0 {
				delete(out, k)
			} else {
				out[k] = m
			}
			continue
		}
		if raw == "" {
			delete(out, k)
			continue
		}
		v, err := typed(k, raw, e.ConfigDefaults[k], base[k])
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	for k, v := range out { // a stored value kept from before this fence is judged again: saving one key never carries a hostile one forward
		if k != SecretsKey {
			if err := plainText(k, v); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// typed reads a value the way the key's kind says: the kind of its default, else of the value it has, else text. The timeout is a whole number of seconds.
func typed(key, raw string, def, cur any) (any, error) {
	if key == connlimit.Key {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return nil, contract.Refuse(422, "The timeout is a whole number of seconds, at least 1.")
		}
		return n, nil
	}
	kind := def
	if kind == nil {
		kind = cur
	}
	if _, isText := kind.(string); isText || kind == nil {
		return raw, plainText(key, raw)
	}
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil, contract.Refuse(422, "The value of %q must be written as JSON (like its default).", key)
	}
	return v, plainText(key, v)
}

func parseSecrets(raw string) (map[string]any, error) {
	m := map[string]any{}
	for _, l := range strings.Split(raw, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		env, name, ok := strings.Cut(l, "=")
		env, name = strings.TrimSpace(env), strings.TrimSpace(name)
		if !ok || !secretEnvRe.MatchString(env) || !secretNameRe.MatchString(name) {
			return nil, contract.Refuse(422, "A secret line is ENV_NAME=secret-name (the name of a secret in the vault, never its value); %q is not.", l)
		}
		m[env] = name
	}
	return m, nil
}
