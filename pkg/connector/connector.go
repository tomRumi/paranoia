// Package connector is the contract between the product and a project's connector (design 4.6): the one executable per project that takes a restore point, restores it, and
// publishes. The product knows no outside system; it runs this program with a verb and reads its answer.
//
// The contract: the executable is installed root-owned at <Root>/<connector name>/connector (a project names its connector in ao.projects.connector; the name is the install directory, not the project). It is run with the verb as argv[1]; stdin is one JSON object (the verb's input and "config", the
// project's non-secret connector_config, and "budget_seconds": the seconds left of this call's limit, which the connector's own waits must fit inside); stdout is one JSON object; a non-zero exit is a failure. Secrets named in the config reach only that process, as environment variables, and the
// caller's own environment does not. Any language. Runner runs it, with a timeout; Validate says what an answer must hold.
package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"agent_orchestrator/pkg/connlimit"
	"agent_orchestrator/pkg/redact"
)

// Profiles are the kinds of target a connector serves, each with its verbs (design 4.6, LLD 4.2). A connector serves one profile and names it in its manifest ("profile"; none
// is DefaultProfile, the one there was before profiles):
//
//	site  a running system changed in place that can be put back: restore points, publish, and `health` asked around every change (guard.go)
//	code      a repository host: a card's branch, its merge request, the CI result of the request's head, the merge; and, for a module that can be registered as a code
//	          host (design v3 M3 §5.1), host_check (the host answers the bot's token: who the bot is, its scopes), repo_list (the repositories the bot may push to), both
//	          called with no project in CodeHostWork, and webhook (the repository's hook to Paranoia's webhook listener, made or kept)
//	provider  a model provider (design v3 M3 §4.1): whether a key works, the provider's models and their limits; called with no project, in ProviderWork. The run's own
//	          model calls never pass through it: the key reaches the run as today (pkg/broker grant.go)
//
// manifest is in every profile: what the connector is. The verb namespace is global (Validate reads the verb alone), so no verb name means two answers: `check` is the site
// profile's and the provider profile's with one answer shape (ok, and problems or text).
var Profiles = map[string][]string{
	"site":     {"manifest", "check", "restore_point", "verify", "restore", "publish", "effect_check", "health"},
	"code":     {"manifest", "health", "branch_open", "mr_open", "ci_status", "ci_log", "ci_runs", "merge", "repo_delete", "host_check", "repo_list", "webhook", "repo_create"},
	"provider": {"manifest", "check", "models", "model_info"},
}

// DefaultProfile is the profile of a manifest that names none.
const DefaultProfile = "site"

// Verbs are the verbs of every profile: the site profile's in the order the design lists them (`health` last: the target's own answer to "does it work"), then the code profile's
// own, then the provider profile's own.
var Verbs = append(append([]string{}, Profiles["site"]...), "branch_open", "mr_open", "ci_status", "ci_log", "ci_runs", "merge", "repo_delete", "host_check", "repo_list", "webhook", "repo_create", "models", "model_info")

// ValidVerb says whether v is a verb of the contract in any profile: what a call may name before the connector's manifest says which profile it serves (a connector exits
// non-zero for a verb it does not have).
func ValidVerb(v string) bool { return slices.Contains(Verbs, v) }

// NeedsSecrets says whether a verb runs with the project's secrets. The manifest says what the connector is (no network, no target), so it gets none: reading the vault for it would
// record a hand-out of a secret nothing used. Every other verb reaches the target and gets the secrets its config names.
func NeedsSecrets(verb string) bool { return verb != "manifest" }

// InProfile says whether v is a verb of the profile p.
func InProfile(p, v string) bool { return slices.Contains(Profiles[p], v) }

var (
	// ErrRequest: the request is not one the contract allows (a verb, a slug, an input field, an environment name). Nothing was started.
	ErrRequest = errors.New("the request breaks the connector contract")
	// ErrNotInstalled: there is no connector at the root-owned path, or what is there is not safe to run (a link, a file someone else may write).
	ErrNotInstalled = errors.New("the connector is not installed as the contract requires")
	// ErrAnswer: the connector ran and its answer does not hold what the contract says.
	ErrAnswer = errors.New("the connector's answer breaks the contract")
)

// CatalogWork is the work directory name of the listing of installed connectors (their manifests are asked there, not in a project's). It is longer than a project slug can be (30),
// so no project has it.
const CatalogWork = "catalog-work-reserved-for-the-broker"

// ProviderWork is the work directory name of every call to a provider module (design M3 §4.1): a provider is of no project. Like CatalogWork it is longer than a project slug.
const ProviderWork = "provider-work-reserved-for-the-broker"

// CodeHostWork is the work directory name of a code host's own calls (host_check, repo_list: design M3 §5.1), which are of no project. Like CatalogWork it is longer than a project slug.
const CodeHostWork = "codehost-work-reserved-for-the-broker"

// Runner runs connectors. How long one call may take is the project's own limit (pkg/connlimit, from its connector_config), not a setting of the runner.
type Runner struct {
	Root     string // where the connectors are installed: <Root>/<connector name>/connector
	WorkRoot string // each connector's working directory is <WorkRoot>/<slug>, made on its first run (0700)
	TrustUID int    // the owner every directory and file on the path must have: 0 (root) in production, the test user in tests
	MaxOut   int    // bytes of stdout (and of stderr) kept; more fails the call. Zero: 1 MiB
}

var (
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	envRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// requiredIn lists, per verb, the input fields that must be non-empty strings.
var requiredIn = map[string][]string{
	"manifest":      nil,
	"check":         nil,
	"restore_point": {"key", "card"},
	"verify":        {"id"},
	"restore":       {"id"},
	"publish":       {"key", "card", "ref"},
	"effect_check":  {"key"},
	"health":        nil,
	"branch_open":   {"card"},
	"mr_open":       {"card"},
	"ci_status":     {"card"},
	"ci_log":        {"card", "sha"},
	"ci_runs":       nil,
	"merge":         {"card"},
	"repo_delete":   nil,
	"host_check":    nil,
	"repo_list":     nil,
	"webhook":       {"url"},
	"repo_create":   {"name"},
	"models":        nil,
	"model_info":    {"model"},
}

// Run calls one verb of the connector installed as name, for the project slug (its working directory and state are the project's own). in is the verb's input (an object, or nil), config the project's non-secret connector_config, secrets the environment variables to give it
// (name -> value). It returns the connector's answer, already checked against the contract and with the values of secrets taken out.
func (r *Runner) Run(ctx context.Context, name, slug, verb string, in any, config map[string]any, secrets map[string]string) ([]byte, error) {
	to := connlimit.Of(config) // the limit covers the whole call, the health looks around a writing verb included
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	out, err := r.guarded(cctx, name, slug, verb, in, config, secrets)
	if err != nil && cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		return nil, fmt.Errorf("the connector's %s timed out after %v (the limit of this project's connector, %s in its config)%s", verb, to, connlimit.Key, unknownAfterCut(verb))
	}
	return out, err
}

// unknownAfterCut is what a cut call to a verb that changes the target must say besides "timed out": the connector was killed, but what it had started on the target (a snapshot, a restore,
// a publish, a merge) may still be running there, so the outcome is unknown, neither failed nor done. A verb that only looks (check, verify, health, effect_check, manifest,
// ci_status, ci_runs, host_check, repo_list) or that is asked again safely (branch_open, mr_open, webhook: they find what the first call made) has nothing to add.
func unknownAfterCut(verb string) string {
	switch verb {
	case "restore_point", "restore", "publish", "merge", "repo_delete", "repo_create":
		return ". The OUTCOME IS UNKNOWN: the call was cut, but the target may still be carrying the " + strings.ReplaceAll(verb, "_", " ") + " out. It did not necessarily fail. Look at the target before anything is asked again"
	}
	return ""
}

// run starts the connector for one verb (the part of Run that knows the process; guard.go wraps it with the health rule).
// request checks a call against the contract before anything starts (a project name, a verb, the verb's required input) and returns the input as an object.
func request(name, slug, verb string, in any) (map[string]any, error) {
	if !slugRe.MatchString(name) {
		return nil, fmt.Errorf("%w: %q is not a connector name", ErrRequest, name)
	}
	if !slugRe.MatchString(slug) {
		return nil, fmt.Errorf("%w: %q is not a project name", ErrRequest, slug)
	}
	if !ValidVerb(verb) {
		return nil, fmt.Errorf("%w: %q is not a verb (%s)", ErrRequest, verb, strings.Join(Verbs, ", "))
	}
	req := map[string]any{}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil || json.Unmarshal(b, &req) != nil {
			return nil, fmt.Errorf("%w: the input of %s must be a JSON object", ErrRequest, verb)
		}
		if req == nil {
			req = map[string]any{}
		}
	}
	for _, f := range requiredIn[verb] {
		if s, _ := req[f].(string); s == "" {
			return nil, fmt.Errorf("%w: %s needs %q", ErrRequest, verb, f)
		}
	}
	return req, nil
}

func (r *Runner) run(ctx context.Context, name, slug, verb string, in any, config map[string]any, secrets map[string]string) ([]byte, error) {
	req, err := request(name, slug, verb, in)
	if err != nil {
		return nil, err
	}
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	var values []string
	names := make([]string, 0, len(secrets))
	for k := range secrets {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !envRe.MatchString(k) || k == "PATH" || k == "HOME" || strings.HasPrefix(k, "LD_") {
			return nil, fmt.Errorf("%w: %q cannot be a secret's environment name", ErrRequest, k)
		}
		env = append(env, k+"="+secrets[k])
		values = append(values, secrets[k])
	}
	if config == nil {
		config = map[string]any{}
	}
	req["config"] = config
	if dl, ok := ctx.Deadline(); ok { // the connector fits its own waits into what is left of the call's limit (the one number, connlimit), instead of a ceiling of its own that the limit cuts first
		req["budget_seconds"] = max(int(time.Until(dl).Seconds()), 1)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("%w: the config cannot be written as JSON: %v", ErrRequest, err)
	}
	exe, err := r.path(name)
	if err != nil {
		return nil, err
	}
	work := filepath.Join(r.WorkRoot, slug)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, fmt.Errorf("the connector's working directory cannot be made: %v", err)
	}
	limit := r.MaxOut
	if limit <= 0 {
		limit = 1 << 20
	}
	cmd := exec.CommandContext(ctx, exe, verb) // the limit is Run's (it reports the timeout, once): the process group is killed when the context runs out
	cmd.Dir, cmd.Env, cmd.Stdin = work, append(env, "HOME="+work), bytes.NewReader(body)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) } // the connector and what it started
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr capped
	stdout.max, stderr.max = limit, limit
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	hide := redact.New(values...)
	say := func(b []byte) string { o, _ := hide.Bytes(b); return strings.TrimSpace(shorten(string(o))) }
	switch {
	case stdout.over || stderr.over:
		return nil, fmt.Errorf("%w: %s printed more than %d bytes", ErrAnswer, verb, limit)
	case runErr != nil:
		return nil, fmt.Errorf("the connector's %s failed (%v): %s", verb, runErr, say(stderr.b.Bytes()))
	}
	out, _ := hide.Bytes(bytes.TrimSpace(stdout.b.Bytes()))
	if err := Validate(verb, out); err != nil {
		return nil, fmt.Errorf("%w (it printed: %s)", err, say(out)) // the connector's own words, as a failed exit gives them; the secrets it was given are hidden
	}
	return out, nil
}

// path is the connector's executable, after the checks: every part owned by TrustUID, nothing on it writable by group or others (a link is mode 0777 on Linux, and Lstat looks at the link
// itself, so a link anywhere on the way is refused by the same rule). A connector that
// someone else could change would run as the broker at the next call (design 2.3).
func (r *Runner) path(name string) (string, error) {
	exe := filepath.Join(r.Root, name, "connector")
	for _, p := range []string{r.Root, filepath.Join(r.Root, name), exe} {
		fi, err := os.Lstat(p)
		if err != nil {
			return "", fmt.Errorf("%w: %s does not exist", ErrNotInstalled, p)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != r.TrustUID {
			return "", fmt.Errorf("%w: %s is not owned by the trusted user (uid %d)", ErrNotInstalled, p, r.TrustUID)
		}
		if fi.Mode()&os.ModeSymlink != 0 { // said outright: a link's own mode is 0777 on Linux, but not everywhere
			return "", fmt.Errorf("%w: %s is a link", ErrNotInstalled, p)
		}
		if fi.Mode().Perm()&0o022 != 0 {
			return "", fmt.Errorf("%w: %s can be written by group or others (%v)", ErrNotInstalled, p, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(exe); fi == nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o100 == 0 {
		return "", fmt.Errorf("%w: %s is not an executable file", ErrNotInstalled, exe)
	}
	return exe, nil
}

// capped keeps up to max bytes and notes that there was more.
type capped struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := c.max - c.b.Len(); len(p) > room {
		c.over = true
		p = p[:max(room, 0)]
	}
	c.b.Write(p)
	return n, nil // keep reading, so the process is not blocked on a full pipe before the cap is reported
}

func shorten(s string) string {
	if len(s) > 4000 {
		return strings.ToValidUTF8(s[:4000], "") + "... (cut; the rest is not kept)"
	}
	return s
}

// Validate checks an answer against the contract: valid JSON, an object, and the fields the verb's row in design 4.6 names, with their types.
func Validate(verb string, out []byte) error {
	bad := func(f string, a ...any) error { return fmt.Errorf("%w: %s: %s", ErrAnswer, verb, fmt.Sprintf(f, a...)) }
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil || m == nil {
		return bad("the answer is not one JSON object")
	}
	str := func(f string) (string, bool) {
		var s string
		return s, m[f] != nil && json.Unmarshal(m[f], &s) == nil
	}
	boolean := func(f string) bool { var b bool; return m[f] != nil && json.Unmarshal(m[f], &b) == nil }
	switch verb {
	case "manifest":
		return validateManifest(out, m, bad)
	case "branch_open", "mr_open", "ci_status", "ci_log", "ci_runs", "merge", "repo_delete", "host_check", "repo_list", "webhook", "repo_create":
		return validateCode(verb, out, bad)
	case "check": // the site profile's (ok, problems) and the provider profile's (ok, text, account): one verb, one shape
		if !boolean("ok") {
			return bad(`"ok" must be true or false`)
		}
		var p []string
		if m["problems"] != nil && json.Unmarshal(m["problems"], &p) != nil {
			return bad(`"problems" must be a list of texts`)
		}
		for _, f := range []string{"text", "account"} {
			if _, ok := str(f); m[f] != nil && !ok {
				return bad(`%q must be a text`, f)
			}
		}
	case "models":
		return validateModels(m, bad)
	case "model_info":
		for _, f := range []string{"context_tokens", "max_output_tokens"} {
			var n int
			if m[f] == nil || json.Unmarshal(m[f], &n) != nil || n < 0 {
				return bad(`%q must be a whole number, 0 or more (0: not known)`, f)
			}
		}
		if _, ok := str("problem"); m["problem"] != nil && !ok {
			return bad(`"problem" must be a text`)
		}
	case "restore_point":
		if id, ok := str("id"); !ok || id == "" {
			return bad(`"id" must be the point's name`)
		}
	case "verify":
		if !boolean("verified") {
			return bad(`"verified" must be true or false`)
		}
	case "restore", "publish":
		if !boolean("ok") {
			return bad(`"ok" must be true or false`)
		}
		if verb == "restore" && m["ran"] != nil && !boolean("ran") { // ran:true = it ran on the target and did not end clean; absent or false = refused, nothing restored
			return bad(`"ran" must be true or false`)
		}
	case "health":
		if !boolean("ok") {
			return bad(`"ok" must be true or false`)
		}
		var p []string
		if m["problems"] != nil && json.Unmarshal(m["problems"], &p) != nil {
			return bad(`"problems" must be a list of texts`)
		}
		var pts map[string]string
		if m["points"] != nil && json.Unmarshal(m["points"], &pts) != nil {
			return bad(`"points" must map a name to "ok" or "bad"`)
		}
		for k, v := range pts {
			if v != "ok" && v != "bad" {
				return bad(`point %q is %q: it must be "ok" or "bad"`, k, v)
			}
		}
	case "effect_check":
		if s, ok := str("state"); !ok || (s != "applied" && s != "not_applied" && s != "unknown") {
			return bad(`"state" must be applied, not_applied or unknown`)
		}
	}
	return nil
}

// validateModels holds a models answer: a "models" list of objects, each with a string id, limits that are whole numbers of 0 or more, and vision true or false.
func validateModels(m map[string]json.RawMessage, bad func(string, ...any) error) error {
	var list []map[string]json.RawMessage
	if m["models"] == nil || json.Unmarshal(m["models"], &list) != nil {
		return bad(`"models" must be a list of objects`)
	}
	for i, e := range list {
		var id string
		if e == nil || e["id"] == nil || json.Unmarshal(e["id"], &id) != nil || strings.TrimSpace(id) == "" {
			return bad(`model %d: "id" must be the provider's model id`, i)
		}
		for _, f := range []string{"context_tokens", "max_output_tokens"} {
			var n int
			if e[f] != nil && (json.Unmarshal(e[f], &n) != nil || n < 0) {
				return bad(`model %s: %q must be a whole number, 0 or more`, id, f)
			}
		}
		var v bool
		if e["vision"] != nil && json.Unmarshal(e["vision"], &v) != nil {
			return bad(`model %s: "vision" must be true or false`, id)
		}
	}
	var text string
	if m["text"] != nil && json.Unmarshal(m["text"], &text) != nil {
		return bad(`"text" must be a text`)
	}
	return nil
}

// Health is the answer of the `health` verb (design 4.6): does the target WORK, by the target's own measure. The product knows no outside system, so it keeps only this shape: ok and the
// words of what is wrong, and Points, the named things the connector looked at ("ok" or "bad"; a web page, a service, a table). Before a change the product records the answer as the
// target's baseline; after the change it compares (Broke): a point that was ok and is not now is a regression even when the connector's overall ok says otherwise.
type Health struct {
	OK       bool              `json:"ok"`
	Problems []string          `json:"problems"`
	Points   map[string]string `json:"points"`
}

// ParseHealth reads a health answer (already checked by Validate).
func ParseHealth(b []byte) (Health, error) {
	var h Health
	err := json.Unmarshal(b, &h)
	return h, err
}

// Bad says whether the target does not work: the connector said not ok, or a point is bad.
func (h Health) Bad() bool {
	if !h.OK {
		return true
	}
	for _, v := range h.Points {
		if v != "ok" {
			return true
		}
	}
	return false
}

// Words says in words what is wrong ("" when healthy).
func (h Health) Words() string {
	var w []string
	w = append(w, h.Problems...)
	var bad []string
	for k, v := range h.Points {
		if v != "ok" {
			bad = append(bad, k)
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		if len(bad) > 3 {
			w = append(w, fmt.Sprintf("%d points are bad, e.g. %s", len(bad), strings.Join(bad[:3], ", ")))
		} else {
			w = append(w, "bad: "+strings.Join(bad, ", "))
		}
	}
	if len(w) == 0 && !h.OK {
		w = append(w, "the connector's health says the target does not work")
	}
	return strings.Join(w, "; ")
}

// Broke lists the points that were ok in the baseline and are not ok now (or are gone): the change broke them.
func Broke(baseline, now Health) []string {
	var out []string
	for k, v := range baseline.Points {
		if v == "ok" && now.Points[k] != "ok" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Judge compares the target now with its baseline taken before the change and says in words what is wrong ("" when the target works and nothing that worked stopped).
func Judge(baseline, now Health) string {
	w := now.Words()
	if broke := Broke(baseline, now); len(broke) > 0 {
		if w != "" {
			w += "; "
		}
		w += "it worked before and does not now: " + strings.Join(broke, "; ")
	}
	return w
}

// Installed lists the connectors that can be run: each directory under Root whose executable passes the same checks as a call (owned by the trusted user, writable by no one else).
func (r *Runner) Installed() []string {
	ents, _ := os.ReadDir(r.Root)
	var out []string
	for _, e := range ents {
		if slugRe.MatchString(e.Name()) {
			if _, err := r.path(e.Name()); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	return out
}
