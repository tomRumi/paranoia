package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeBao is just enough of OpenBao's HTTP API: AppRole login, KV v2 data and metadata. Tokens decide the role: "tok-r" reads, "tok-w" only writes.
type fakeBao struct {
	srv    *httptest.Server
	data   map[string]map[string]any
	ver    map[string]int
	logins atomic.Int32
	reads  atomic.Int32
	urls   []string
}

func newFakeBao(t *testing.T) *fakeBao {
	f := &fakeBao{data: map[string]map[string]any{}, ver: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBao) serve(w http.ResponseWriter, r *http.Request) {
	f.urls = append(f.urls, r.URL.String())
	p := strings.TrimPrefix(r.URL.Path, "/v1/")
	if p == "auth/approle/login" {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		f.logins.Add(1)
		tok := map[string]string{"rid-r:sid-r": "tok-r", "rid-w:sid-w": "tok-w"}[in["role_id"]+":"+in["secret_id"]]
		if tok == "" {
			http.Error(w, `{"errors":["denied"]}`, 400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": tok, "lease_duration": 3600}})
		return
	}
	tok := r.Header.Get("X-Vault-Token")
	parts := strings.SplitN(p, "/", 3) // mount, data|metadata, path
	if len(parts) < 3 {
		http.NotFound(w, r)
		return
	}
	key := parts[0] + "/" + parts[2]
	switch {
	case parts[1] == "data" && r.Method == "GET":
		if tok != "tok-r" {
			http.Error(w, `{"errors":["permission denied"]}`, 403)
			return
		}
		f.reads.Add(1)
		d, ok := f.data[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": d, "metadata": map[string]any{"version": f.ver[key]}}})
	case parts[1] == "data" && r.Method == "POST":
		if tok != "tok-w" {
			http.Error(w, `{"errors":["permission denied"]}`, 403)
			return
		}
		var in struct {
			Data    map[string]any
			Options struct{ Cas *int }
		}
		json.NewDecoder(r.Body).Decode(&in)
		if in.Options.Cas != nil && *in.Options.Cas != f.ver[key] {
			http.Error(w, `{"errors":["check-and-set parameter did not match the current version"]}`, 400)
			return
		}
		f.data[key] = in.Data
		f.ver[key]++
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"version": f.ver[key]}})
	case parts[1] == "metadata" && r.Method == "GET":
		if _, ok := f.data[key]; !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"current_version": f.ver[key]}})
	default:
		http.NotFound(w, r)
	}
}

func role(t *testing.T, id, secret string) Role {
	d := t.TempDir()
	r := Role{filepath.Join(d, "rid"), filepath.Join(d, "sid")}
	os.WriteFile(r.RoleIDFile, []byte(id+"\n"), 0o600)
	os.WriteFile(r.SecretIDFile, []byte(secret+"\n"), 0o600)
	return r
}

func TestReadWriteAndTheCache(t *testing.T) {
	f := newFakeBao(t)
	f.data["m/a/b"], f.ver["m/a/b"] = map[string]any{"value": "s3cret-value", "other": "x"}, 1
	rd := &Client{Addr: f.srv.URL, Role: role(t, "rid-r", "sid-r")}
	ctx := context.Background()
	v, err := rd.Read(ctx, "m", "a/b", "value")
	if err != nil || v != "s3cret-value" {
		t.Fatalf("read: %q %v", v, err)
	}
	rd.Read(ctx, "m", "a/b", "other")
	if f.reads.Load() != 1 || f.logins.Load() != 1 {
		t.Fatalf("one entry read twice must be one request and one login: reads %d logins %d", f.reads.Load(), f.logins.Load())
	}
	if _, err := rd.Read(ctx, "m", "a/b", "nofield"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing field: %v", err)
	}
	if _, err := rd.Read(ctx, "m", "nope", "value"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing entry: %v", err)
	}
	// the writer cannot read, the reader cannot write (the roles are what the policies say)
	wr := &Client{Addr: f.srv.URL, Role: role(t, "rid-w", "sid-w"), CacheTTL: -1}
	if _, err := wr.Read(ctx, "m", "a/b", "value"); err == nil {
		t.Fatal("the writer role read a value")
	}
	if _, err := rd.Write(ctx, "m", "a/b", map[string]any{"value": "z"}, -1); err == nil {
		t.Fatal("the reader role wrote")
	}
	ver, err := wr.Write(ctx, "m", "a/b", map[string]any{"value": "new-value", "other": "x"}, -1)
	if err != nil || ver != 2 {
		t.Fatalf("write: %d %v", ver, err)
	}
	m, err := wr.MetaOf(ctx, "m", "a/b")
	if err != nil || m.CurrentVersion != 2 {
		t.Fatalf("meta: %+v %v", m, err)
	}
	for _, u := range f.urls { // a value or an id never travels in a URL
		if strings.Contains(u, "s3cret") || strings.Contains(u, "sid-") || strings.Contains(u, "new-value") {
			t.Fatalf("a secret in a URL: %s", u)
		}
	}
}

func TestLoginRefusedAndErrorsCarryNoValues(t *testing.T) {
	f := newFakeBao(t)
	c := &Client{Addr: f.srv.URL, Role: role(t, "rid-r", "WRONG-secret-id")}
	_, err := c.Read(context.Background(), "m", "a", "f")
	if err == nil || strings.Contains(err.Error(), "WRONG-secret-id") || strings.Contains(err.Error(), "rid-r") {
		t.Fatalf("login error: %v", err)
	}
	c2 := &Client{Addr: f.srv.URL, Role: Role{"/nonexistent/a", "/nonexistent/b"}}
	if _, err := c2.Read(context.Background(), "m", "a", "f"); err == nil {
		t.Fatal("no files, no login")
	}
}

// SetField keeps the other fields, creates a missing entry, and a check-and-set conflict is read again and merged, never overwritten.
func TestSetFieldKeepsTheOtherFieldsAndUsesCheckAndSet(t *testing.T) {
	f := newFakeBao(t)
	f.data["m/e"], f.ver["m/e"] = map[string]any{"a": "A1", "b": "B1", "n": 7.0}, 1
	rd := &Client{Addr: f.srv.URL, Role: role(t, "rid-r", "sid-r")}
	wr := &Client{Addr: f.srv.URL, Role: role(t, "rid-w", "sid-w"), CacheTTL: -1}
	ctx := context.Background()
	rd.ReadEntry(ctx, "m", "e") // cached
	if v, err := SetField(ctx, rd, wr, "m", "e", "a", "A2"); err != nil || v != 2 {
		t.Fatalf("set: %d %v", v, err)
	}
	if v, err := SetField(ctx, rd, wr, "m", "e", "b", "B2"); err != nil || v != 3 {
		t.Fatalf("set: %d %v", v, err)
	}
	if d := f.data["m/e"]; d["a"] != "A2" || d["b"] != "B2" || d["n"] != 7.0 {
		t.Fatalf("entry: %v (a field of another type must survive too)", d)
	}
	if got, _ := rd.Read(ctx, "m", "e", "a"); got != "A2" {
		t.Fatalf("the reader's cache still has %q", got)
	}
	if v, err := SetField(ctx, rd, wr, "m", "new", "a", "A"); err != nil || v != 1 || f.data["m/new"]["a"] != "A" {
		t.Fatalf("a missing entry is created: %d %v %v", v, err, f.data["m/new"])
	}
	// a write racing a stale version is refused by the vault, not applied
	if _, err := wr.Write(ctx, "m", "e", map[string]any{"a": "X"}, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("a write at an old version: %v", err)
	}
	if f.data["m/e"]["a"] != "A2" {
		t.Fatal("the conflicting write was applied")
	}
}

// What the cache holds is never the map a caller holds: a caller that writes into its answer (SetField does) changes nothing another caller reads, and two calls at once do not share a map.
func TestTheCacheNeverSharesItsMap(t *testing.T) {
	f := newFakeBao(t)
	f.data["m/e"], f.ver["m/e"] = map[string]any{"a": "A1"}, 1
	rd := &Client{Addr: f.srv.URL, Role: role(t, "rid-r", "sid-r")}
	ctx := context.Background()
	for _, read := range []func(context.Context, string, string) (map[string]any, int, error){rd.ReadEntryFresh, rd.ReadEntry} {
		m, _, err := read(ctx, "m", "e")
		if err != nil {
			t.Fatal(err)
		}
		m["a"] = "never accepted by the vault"
		if got, _ := rd.Read(ctx, "m", "e", "a"); got != "A1" {
			t.Fatalf("a caller's change reached the cache: %q", got)
		}
	}
}
