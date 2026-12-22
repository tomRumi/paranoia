package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"time"

	"agent_orchestrator/pkg/broker"
)

// The fake broker's secret side: it keeps values the way the vault would (the test may look, the app may not) and answers meta with versions only.
func (f *flaky) WriteSecretBy(_ context.Context, name, v string, by int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWrite {
		return &broker.AdminError{Status: 502, Path: "/secrets/" + name, Body: "the vault refused " + v}
	}
	f.written[name] = v
	if f.versions == nil {
		f.versions = map[string]int{}
	}
	f.versions[pathOf(name)]++
	return nil
}

func (f *flaky) SecretMeta(_ context.Context) ([]broker.SecretMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
	var out []broker.SecretMeta
	for p, v := range f.versions {
		out = append(out, broker.SecretMeta{Path: p, Version: v, UpdatedAt: &now})
	}
	return out, nil
}

// pathOf drops the field: projects/<slug>/<name>/<field> lives at projects/<slug>/<name>. A seeded row is set under its plain name, which has no field to drop.
func pathOf(ref string) string {
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[:i]
	}
	return ref
}

const hush = "hunter2-never-shown"

type urlSite struct {
	pool *pgxpool.Pool
	ts   *httptest.Server
	c    *http.Client
}

func project(t *testing.T) (*flaky, *urlSite) {
	b := &flaky{written: map[string]string{}, versions: map[string]int{"projects/guinea/browser-admin": 3}}
	pool, ts := newSite(t, b)
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form)
	b.mu.Lock()
	b.written = map[string]string{} // what the creation wrote (the vault folder's expected-keys document) is not a value set through the page, which these tests judge
	b.mu.Unlock()
	return b, &urlSite{pool: pool, ts: ts, c: c}
}

// The Overview's Credentials section is a summary (design v3 M3 §3.4): the project's own credentials with their class in words and the vault's version, never a value, and the link to
// Resources → Credentials, where they are added, set and removed. Managed rows (expected-keys) are not listed. A member sees no section.
func TestTheOverviewSummarisesTheProjectsCredentials(t *testing.T) {
	_, x := project(t)
	ctx := context.Background()
	if _, err := x.pool.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind,label) VALUES ('projects/guinea/browser-admin/username','projects/guinea/browser-admin','username','tool','browser-admin'),
		('projects/guinea/gh/value','projects/guinea/gh','value','file','gh')`); err != nil {
		t.Fatal(err)
	}
	_, body, _ := send(t, x.c, x.ts, "GET", "/projects/guinea", nil)
	for _, want := range []string{"browser-admin", "holds a value, version 3", "2026-11-12 09:30", "Agents never see it.", "The agent and its tools can read it.", `href="/integrations/credentials?project=guinea"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the summary lacks %q", want)
		}
	}
	if strings.Contains(body, "expected-keys") || strings.Contains(body, "<textarea") || strings.Contains(body, `action="/projects/guinea/secrets`) {
		t.Errorf("the summary lists a managed row or still has a write form")
	}
	if _, body, _ := send(t, login(t, x.ts, "guest"), x.ts, "GET", "/projects/guinea", nil); strings.Contains(body, `id="secrets"`) {
		t.Errorf("a member sees the credentials")
	}
}
