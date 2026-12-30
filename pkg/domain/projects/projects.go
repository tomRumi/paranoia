// Package projects is the pure part of a project's settings (design v3 M5): what a save is made of and the rules a connector's config is held to. It reads no database: the
// service (pkg/service/projects) applies these rules, and the store is behind UnitOfWork.
package projects

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// ErrNoBroker: this instance has no broker, so the installed connectors cannot be listed.
var ErrNoBroker = errors.New("this instance has no broker, so the installed connectors cannot be listed")

// Project is a project's settings as the Settings page shows and saves them.
type Project struct {
	ID           int64
	Slug         string
	Goals        string
	MaxAgents    int
	WIPLimit     int
	ReviewRounds *int // nil: no limit
	Active       bool
	Evidence     []byte
	Connector    *string
	Config       []byte // the connector's config: the owner's overrides only
	System       bool
	OnCodeHost   bool   // the project's connector is built from a code host (code_host_id): its connector and config are the host's, not editable by hand
	SharedPlaces string // shared lists and documents, one a line: they make no card wait (contract.Shared)
}

// VersionRow is one saved version of a project's goals.
type VersionRow struct {
	Version int
	Who, At string
	Note    string
}

// SecretRef is a declared secret: where it lives in the vault and its kind.
type SecretRef struct{ Path, Kind string }

// Pick is the connector section of a form: the connector chosen ("" = none).
type Pick struct{ Name string }

// Settings is the Settings form as it was posted, whoever posts it (the page, the deputy-owner).
type Settings struct {
	Goals        string
	MaxAgents    int
	WIPLimit     int
	ReviewRounds string // "" = no limit
	Active       bool
	// SharedPlaces nil: the form did not carry the field; it is left as it is.
	SharedPlaces *string

	EvidenceKind, EvidenceURL, EvidencePages string

	// Connector nil: the form did not carry the connector section (the installed connectors could not be listed); the connector is left as it is. A pick equal to the stored
	// connector is no pick.
	Connector *Pick
	// Config is the posted config fields by key (the page's cfg_<key>): the values of the connector's declared keys, the timeout and the secrets box (ENV=name lines).
	Config map[string]string
}

// Offer is what a project's connector offers (its verbs), as the binding rules read it. Err is the finding in words when the connector could not be asked.
type Offer struct {
	Verbs         []string
	PublishIsNoop bool
	Err           string
}

// Gap is one plain thing a project lacks before it can run its workflow, and the page that fixes it.
type Gap struct{ Text, Href string }

// Unready is the refusal of a project that cannot be turned on yet: the sentence, and each thing to do with the page that does it.
type Unready struct {
	contract.Refusal
	Fixes []Gap
}

// ParseRounds reads the Review rounds field: empty is no limit (nil), else a whole number of at least 1. ok is false for anything else.
func ParseRounds(s string) (rr *int, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return nil, false
	}
	return &n, true
}

// SameConn says whether two connector names are the same (nil: none).
func SameConn(a, b *string) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

// ConnName is a connector's name in words.
func ConnName(c *string) string {
	if c == nil {
		return "none"
	}
	return *c
}

// OrObj is the config as JSON: an empty one is {}.
func OrObj(b []byte) []byte {
	if len(b) == 0 {
		return []byte("{}")
	}
	return b
}

// Show is a config value as the page shows it.
func Show(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// SecretLines writes the secret names of a config as the page's lines, ENV=name.
func SecretLines(cfg map[string]any) string {
	m, _ := cfg[SecretsKey].(map[string]any)
	var lines []string
	for env, v := range m {
		lines = append(lines, env+"="+Show(v))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// CfgEdited says whether a posted config field differs from what the page showed (the stored value; a secrets box compared line by line).
func CfgEdited(stored []byte, posted map[string]string) bool {
	var cur map[string]any
	json.Unmarshal(stored, &cur)
	lines := func(t string) string {
		var l []string
		for _, x := range strings.Split(t, "\n") {
			if x = strings.TrimSpace(x); x != "" {
				l = append(l, x)
			}
		}
		sort.Strings(l)
		return strings.Join(l, "\n")
	}
	for k, v := range posted {
		raw := strings.TrimSpace(v)
		if k == SecretsKey {
			if lines(raw) != lines(SecretLines(cur)) {
				return true
			}
		} else if v, had := cur[k]; (had && raw != Show(v)) || (!had && raw != "") {
			return true
		}
	}
	return false
}

// SecretRepo looks a declared secret up by its name.
type SecretRepo interface {
	// SecretRef is the secret of that name; ok is false when there is none.
	SecretRef(ctx context.Context, name string) (ref SecretRef, ok bool, err error)
}

// CheckSecrets refuses a secret name the project may not hand its connector: the vault path of a named secret must lie under projects/<slug>/ (connector_only ones included; the broker
// applies the same rule when it reads the value, so a name that would fail there fails here, in words, at save), and it must be a tool credential.
func CheckSecrets(ctx context.Context, r SecretRepo, slug string, cfg map[string]any) error {
	if slug == "" {
		return contract.Refuse(400, "a secret is named for a project, and no project was named")
	}
	m, _ := cfg[SecretsKey].(map[string]any)
	for _, env := range sortedKeys(m) {
		name := Show(m[env])
		ref, ok, err := r.SecretRef(ctx, name)
		if err != nil {
			return err
		}
		if !ok {
			return contract.Refuse(422, "%s=%s: there is no secret named %q in the vault list. Name one of this project's secrets; nothing was saved.", env, name, name)
		}
		if !strings.HasPrefix(ref.Path, "projects/"+slug+"/") {
			return contract.Refuse(422, "%s=%s: the secret %q is not this project's (only secrets under projects/%s/ can be named here); nothing was saved.", env, name, name, slug)
		}
		if c := integrations.CredentialClass(ref.Kind); c != integrations.ClassTool { // one class per credential (design v3 M3 §3.1): a connector is handed tool credentials only
			return contract.Refuse(422, "%s=%s: the secret %q is a %s credential (%s) and a connector takes a tool credential; make a second credential with its own name for this use (Resources → Credentials, Duplicate as…). Nothing was saved.", env, name, name, strings.ToLower(c.Title()), c.Words())
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// TimeoutKey is the connector_config field that holds the connector's timeout.
const TimeoutKey = connlimit.Key

// PageLines reads one page address per line.
func PageLines(raw string) (out []string) {
	for _, l := range strings.Split(raw, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
