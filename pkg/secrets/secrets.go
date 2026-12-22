// Package secrets reads and writes values in OpenBao over its HTTP API (KV version 2) with an AppRole identity whose role-id and secret-id are files. It is the only
// package that holds a vault token. Nothing here prints a value: errors carry paths and status codes only.
//
// Native behaviour used (OpenBao/Vault HTTP API, the same as `bao`): POST /v1/auth/approle/login {role_id, secret_id} returns auth.client_token and lease_duration;
// KV v2 reads GET /v1/<mount>/data/<path> (data.data.<field>, data.metadata.version); writes POST /v1/<mount>/data/<path> {"data":{...}}; names and versions without values:
// GET /v1/<mount>/metadata/<path>, LIST /v1/<mount>/metadata/<dir>. The token travels in the X-Vault-Token header, never on a command line.
package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Role is an AppRole identity: two files, read at every login (so a rotated secret-id is picked up).
type Role struct{ RoleIDFile, SecretIDFile string }

// Client talks to one OpenBao with one Role.
type Client struct {
	Addr string // http://127.0.0.1:8200
	Role Role
	HTTP *http.Client
	// CacheTTL is how long a read value is kept (design 2.3: 60 s). Zero: 60 s. Negative: no cache.
	CacheTTL time.Duration

	mu     sync.Mutex
	token  string
	expiry time.Time
	cache  map[string]cached
}

type cached struct {
	val map[string]any
	ver int
	at  time.Time
}

// ErrNotFound: the path holds nothing.
var ErrNotFound = errors.New("secret not found")

func (c *Client) hc() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *Client) login(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expiry) {
		return c.token, nil
	}
	rid, err := os.ReadFile(c.Role.RoleIDFile)
	if err != nil {
		return "", fmt.Errorf("vault login: %w", err)
	}
	sid, err := os.ReadFile(c.Role.SecretIDFile)
	if err != nil {
		return "", fmt.Errorf("vault login: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"role_id": strings.TrimSpace(string(rid)), "secret_id": strings.TrimSpace(string(sid))})
	req, _ := http.NewRequestWithContext(ctx, "POST", c.Addr+"/v1/auth/approle/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc().Do(req)
	if err != nil {
		return "", fmt.Errorf("vault login: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out.Auth.ClientToken == "" {
		return "", fmt.Errorf("vault login refused (HTTP %d)", resp.StatusCode)
	}
	c.token = out.Auth.ClientToken
	ttl := time.Duration(out.Auth.LeaseDuration) * time.Second
	if ttl <= 0 || ttl > time.Hour {
		ttl = time.Hour
	}
	c.expiry = time.Now().Add(ttl * 8 / 10)
	return c.token, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	tok, err := c.login(ctx)
	if err != nil {
		return 0, nil, err
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, c.Addr+"/v1/"+path, rd)
	req.Header.Set("X-Vault-Token", tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == 403 { // the token may have been revoked: log in again next time
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
	}
	return resp.StatusCode, b, nil
}

// Read returns one field of an entry. mount/path is the KV v2 location: Read(ctx, "agent_orchestrator", "providers/openrouter", "api_key").
func (c *Client) Read(ctx context.Context, mount, path, field string) (string, error) {
	data, _, err := c.ReadEntry(ctx, mount, path)
	if err != nil {
		return "", err
	}
	v, ok := data[field]
	if !ok {
		return "", fmt.Errorf("%s/%s has no field %q: %w", mount, path, field, ErrNotFound)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s/%s field %q is not a string", mount, path, field)
	}
	return s, nil
}

// ReadEntry returns all fields and the version of an entry (cached CacheTTL).
func (c *Client) ReadEntry(ctx context.Context, mount, path string) (map[string]any, int, error) {
	return c.readEntry(ctx, mount, path, true)
}

// ReadEntryFresh is ReadEntry that never answers from the cache: for a read whose answer decides a write.
func (c *Client) ReadEntryFresh(ctx context.Context, mount, path string) (map[string]any, int, error) {
	return c.readEntry(ctx, mount, path, false)
}

// Forget drops the cached copy of an entry: the next read asks the vault.
func (c *Client) Forget(mount, path string) {
	c.mu.Lock()
	delete(c.cache, mount+"/"+path)
	c.mu.Unlock()
}

func (c *Client) readEntry(ctx context.Context, mount, path string, useCache bool) (map[string]any, int, error) {
	key := mount + "/" + path
	ttl := c.CacheTTL
	if ttl == 0 {
		ttl = 60 * time.Second
	}
	if ttl > 0 && useCache {
		c.mu.Lock()
		if e, ok := c.cache[key]; ok && time.Since(e.at) < ttl {
			c.mu.Unlock()
			return maps.Clone(e.val), e.ver, nil // the caller's own copy: SetField writes into its answer
		}
		c.mu.Unlock()
	}
	code, b, err := c.do(ctx, "GET", mount+"/data/"+path, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("vault read %s: %w", key, err)
	}
	switch code {
	case 200:
	case 404:
		return nil, 0, fmt.Errorf("%s: %w", key, ErrNotFound)
	default:
		return nil, 0, fmt.Errorf("vault read %s: HTTP %d", key, code)
	}
	var out struct {
		Data struct {
			Data     map[string]any `json:"data"`
			Metadata struct {
				Version int `json:"version"`
			} `json:"metadata"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &out) != nil || out.Data.Data == nil {
		return nil, 0, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	if ttl > 0 {
		c.mu.Lock()
		if c.cache == nil {
			c.cache = map[string]cached{}
		}
		c.cache[key] = cached{maps.Clone(out.Data.Data), out.Data.Metadata.Version, time.Now()}
		c.mu.Unlock()
	}
	return out.Data.Data, out.Data.Metadata.Version, nil
}

// ErrConflict: a check-and-set write found the entry changed since it was read.
var ErrConflict = errors.New("the entry changed since it was read")

// Write stores the fields as a NEW version of the entry (KV v2 replaces the whole entry: pass every field it should keep). Used with the writer role only. cas >= 0 is KV v2's
// check-and-set: the write succeeds only if the entry is still at that version (0: only if it does not exist yet), otherwise ErrConflict; -1 writes unconditionally.
func (c *Client) Write(ctx context.Context, mount, path string, fields map[string]any, cas int) (int, error) {
	body := map[string]any{"data": fields}
	if cas >= 0 {
		body["options"] = map[string]any{"cas": cas}
	}
	code, b, err := c.do(ctx, "POST", mount+"/data/"+path, body)
	if err != nil {
		return 0, fmt.Errorf("vault write %s/%s: %w", mount, path, err)
	}
	if code == 400 && strings.Contains(string(b), "check-and-set") {
		return 0, fmt.Errorf("vault write %s/%s: %w", mount, path, ErrConflict)
	}
	if code != 200 && code != 204 {
		return 0, fmt.Errorf("vault write %s/%s: HTTP %d", mount, path, code)
	}
	c.Forget(mount, path)
	var out struct {
		Data struct {
			Version int `json:"version"`
		} `json:"data"`
	}
	json.Unmarshal(b, &out)
	return out.Data.Version, nil
}

// SetField sets one field of an entry and keeps the others (KV v2 replaces a whole entry, so every write carries all of its fields). It reads the entry with the read role,
// from the vault and not from the cache (a cached copy may predate the last write and would put an old value back), and refuses to write when that read fails for any reason but
// "the entry does not exist yet" (a write from a failed read would drop the other fields). The write uses check-and-set on the version it read: a change in between is a conflict,
// read again and tried again, never overwritten. The read role's cache forgets the entry afterwards, so the next run is given the new value at once.
func SetField(ctx context.Context, reader, writer *Client, mount, path, field, value string) (int, error) {
	for try := 0; try < 4; try++ {
		fields, ver := map[string]any{}, 0
		cur, v, err := reader.ReadEntryFresh(ctx, mount, path)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return 0, fmt.Errorf("nothing was written, the entry could not be read first: %w", err)
		default:
			fields, ver = cur, v
		}
		fields[field] = value
		nv, err := writer.Write(ctx, mount, path, fields, ver)
		if errors.Is(err, ErrConflict) {
			continue
		}
		reader.Forget(mount, path)
		return nv, err
	}
	return 0, fmt.Errorf("vault write %s/%s: %w", mount, path, ErrConflict)
}

// Meta is what may be shown about an entry: names and versions, never a value.
type Meta struct {
	Path           string
	CurrentVersion int
	UpdatedAt      time.Time
}

// MetaOf returns the version metadata of one entry.
func (c *Client) MetaOf(ctx context.Context, mount, path string) (Meta, error) {
	code, b, err := c.do(ctx, "GET", mount+"/metadata/"+path, nil)
	if err != nil {
		return Meta{}, err
	}
	if code == 404 {
		return Meta{}, ErrNotFound
	}
	if code != 200 {
		return Meta{}, fmt.Errorf("vault metadata %s/%s: HTTP %d", mount, path, code)
	}
	var out struct {
		Data struct {
			CurrentVersion int       `json:"current_version"`
			UpdatedTime    time.Time `json:"updated_time"`
		} `json:"data"`
	}
	json.Unmarshal(b, &out)
	return Meta{Path: mount + "/" + path, CurrentVersion: out.Data.CurrentVersion, UpdatedAt: out.Data.UpdatedTime}, nil
}

// List returns the entries and folders directly under mount/prefix (KV v2 metadata LIST; a folder ends in "/"). A prefix with nothing under it is an empty list.
func (c *Client) List(ctx context.Context, mount, prefix string) ([]string, error) {
	code, b, err := c.do(ctx, "LIST", mount+"/metadata/"+strings.TrimSuffix(prefix, "/")+"/", nil)
	if err != nil {
		return nil, err
	}
	if code == 404 {
		return nil, nil
	}
	if code != 200 {
		return nil, fmt.Errorf("vault list %s/%s: HTTP %d", mount, prefix, code)
	}
	var out struct {
		Data struct {
			Keys []string `json:"keys"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out.Data.Keys, nil
}

// Destroy deletes the entry mount/path with every version and its metadata, for good (KV v2 DELETE on metadata). An entry that does not exist is not an error.
func (c *Client) Destroy(ctx context.Context, mount, path string) error {
	code, _, err := c.do(ctx, "DELETE", mount+"/metadata/"+path, nil)
	if err != nil {
		return err
	}
	if code != 204 && code != 200 && code != 404 {
		return fmt.Errorf("vault delete %s/%s: HTTP %d", mount, path, code)
	}
	return nil
}
