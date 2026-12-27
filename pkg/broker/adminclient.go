package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/memory"
)

// AdminClient is the app's (and the seed command's) side of the broker's admin socket for what is not a run: memory namespaces, memory calls, secret writes. The app holds no token and no
// vault identity; it asks, and the broker does it with what it holds.
type AdminClient struct{ Sock string }

// AdminError is the broker's refusal of a call: its HTTP status and its words (what the connector or the broker said). Callers that care why (cmd/ao connhealth) read Status; the text is what it always was.
type AdminError struct {
	Status int
	Path   string
	Body   string
}

// Permanent says that asking again will not help (the broker refused the request itself: Refusal); a 408, a 429, a 5xx or no answer may pass later.
func (e *AdminError) Permanent() bool { return Refusal(e.Status) }

func (e *AdminError) Error() string {
	return fmt.Sprintf("the broker refused %s (HTTP %d): %s", e.Path, e.Status, e.Body)
}

func (c AdminClient) post(ctx context.Context, path string, in any) ([]byte, error) {
	return c.postFor(ctx, path, in, 90*time.Second)
}

// postFor is post with the client's own cap; zero is none, the caller's context governs (a connector call: its limit is the project's, pkg/connlimit, not a number of this client).
func (c AdminClient) postFor(ctx context.Context, path string, in any, cap time.Duration) ([]byte, error) {
	body, _ := json.Marshal(in)
	hc := unixClient(c.Sock, cap)
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://broker"+path, bytes.NewReader(body))
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the broker's admin socket does not answer: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		keep := 400
		if strings.HasPrefix(path, "/connector/") || path == "/proposal/run" { // a connector's reason reaches the engineer whole, as long as the runner keeps it; a confirmed call's reaches the owner
			keep = 4000
		}
		return nil, &AdminError{Status: resp.StatusCode, Path: path, Body: cut.Short(string(bytes.TrimSpace(b)), keep)}
	}
	return b, nil
}

// Call asks the broker to run one verb of the project's connector (pkg/connector): it is what the engine's Connector is (pkg/engine/deps.go). It waits as long as ctx allows: the engine's bound for the call derives from the project's connector limit (pkg/connlimit), the same number the broker kills the connector at. The answer is the connector's own JSON.
func (c AdminClient) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	if in == nil {
		in = map[string]any{}
	}
	return c.postFor(ctx, "/connector/"+project+"/"+verb, in, 0)
}

// PurgeStep asks the broker for one step of an archived project's delete (POST /purge/<project>/<step>, purge.go: repo, memory or vault) and returns what it removed, in words.
// It waits as long as ctx allows (a repository delete is a connector call).
func (c AdminClient) PurgeStep(ctx context.Context, project, step string) (string, error) {
	b, err := c.postFor(ctx, "/purge/"+project+"/"+step, nil, 0)
	if err != nil {
		return "", err
	}
	var out struct {
		Said string `json:"said"`
	}
	return out.Said, json.Unmarshal(b, &out)
}

// GitRemote asks where the project's repository is on the code host, with the token for one git call (POST /git/<project>). OK false: it has none.
func (c AdminClient) GitRemote(ctx context.Context, project string) (GitRemote, error) {
	var g GitRemote
	b, err := c.post(ctx, "/git/"+project, nil)
	if err != nil {
		return g, err
	}
	return g, json.Unmarshal(b, &g)
}

// Installed lists the connectors installed on the broker, each with its manifest (GET /connectors).
func (c AdminClient) Installed(ctx context.Context) ([]connector.Offered, error) {
	hc := unixClient(c.Sock, 60*time.Second)
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://broker/connectors", nil)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the broker's admin socket does not answer: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		return nil, &AdminError{Status: resp.StatusCode, Path: "/connectors", Body: cut.Short(string(bytes.TrimSpace(b)), 400)}
	}
	var out []connector.Offered
	return out, json.Unmarshal(b, &out)
}

// CheckServer asks the broker for the owner's check of an MCP server (POST /mcp/<server>/check): one tools/list with the server's credential, the offered names recorded. project is the one the
// form is opened on (its secrets are the ones the credential may be).
func (c AdminClient) CheckServer(ctx context.Context, server, project string) (ServerCheck, error) {
	var out ServerCheck
	b, err := c.postFor(ctx, "/mcp/"+url.PathEscape(server)+"/check", map[string]string{"project": project}, 40*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(b, &out)
}

// MemoryEnsure makes the namespace's tokens and token file (scope: project, agent or shared).
func (c AdminClient) MemoryEnsure(ctx context.Context, ns, scope string) error {
	_, err := c.post(ctx, "/memory/ensure", map[string]string{"namespace": ns, "scope": scope})
	return err
}

// MemoryCall runs one hms tool as the namespace's admin or read token.
func (c AdminClient) MemoryCall(ctx context.Context, ns string, kind memory.Kind, tool string, args map[string]any) (string, error) {
	b, err := c.post(ctx, "/memory/call", map[string]any{"namespace": ns, "kind": string(kind), "tool": tool, "args": args})
	return string(b), err
}

// MemoryCurate runs the memory service's `curate -pending` (max notes) or `-submit` (answer) for one project's namespace and answers what it printed (POST /memory/curate).
func (c AdminClient) MemoryCurate(ctx context.Context, ns, verb string, max int, answer string) (string, error) {
	b, err := c.postFor(ctx, "/memory/curate", map[string]any{"namespace": ns, "verb": verb, "max": max, "answer": answer}, CurateTimeout+time.Minute)
	return string(b), err
}

// Notify asks the broker to publish one message to the owner's phone (POST /notify): the broker resolves the ntfy server, the topic and the token. priority is ntfy's, 1 to 5.
func (c AdminClient) Notify(ctx context.Context, title, text string, priority int) error {
	_, err := c.postFor(ctx, "/notify", map[string]any{"title": title, "text": text, "priority": priority}, 30*time.Second)
	return err
}

// NotifyStatus asks the broker whether phone alerts can be sent, and how the last push went (GET /notify).
func (c AdminClient) NotifyStatus(ctx context.Context) (NotifyStatus, error) {
	var st NotifyStatus
	hc := unixClient(c.Sock, 10*time.Second)
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://broker/notify", nil)
	resp, err := hc.Do(req)
	if err != nil {
		return st, fmt.Errorf("the broker's admin socket does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return st, &AdminError{Status: resp.StatusCode, Path: "/notify"}
	}
	return st, json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&st)
}

// WriteSecret writes a new version of the secret the app named (write only; the broker never returns a value).
func (c AdminClient) WriteSecret(ctx context.Context, name, value string) error {
	_, err := c.post(ctx, "/secrets/"+name, map[string]any{"value": value})
	return err
}

// WriteSecretBy is WriteSecret with the person it is written for, so the journal row names them (the value is never recorded).
func (c AdminClient) WriteSecretBy(ctx context.Context, name, value string, by int64) error {
	_, err := c.post(ctx, "/secrets/"+name, map[string]any{"value": value, "by": by})
	return err
}

// SecretMeta is what the broker says about one secret name: where it lives, its version and when it was written, when a run last used it. Never a value.
type SecretMeta struct {
	Name       string     `json:"name"`
	Path       string     `json:"path"`
	Version    int        `json:"version"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	LastUsedBy string     `json:"last_used_by,omitempty"`
}

// SecretMeta lists the names the vault is known by with their versions (GET /secrets/meta). Version 0: the vault holds nothing there yet.
func (c AdminClient) SecretMeta(ctx context.Context) ([]SecretMeta, error) {
	hc := unixClient(c.Sock, 20*time.Second)
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://broker/secrets/meta", nil)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the broker's admin socket does not answer: %w", err)
	}
	defer resp.Body.Close()
	var items []SecretMeta
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&items) != nil {
		return nil, fmt.Errorf("the broker's secret list cannot be read (HTTP %d)", resp.StatusCode)
	}
	return items, nil
}

// SecretExists says whether the vault holds an entry at "mount/path" (names and versions only).
func (c AdminClient) SecretExists(ctx context.Context, bao string) (bool, error) {
	items, err := c.SecretMeta(ctx)
	if err != nil {
		return false, err
	}
	for _, it := range items {
		if it.Path == bao && it.Version > 0 {
			return true, nil
		}
	}
	return false, nil
}
