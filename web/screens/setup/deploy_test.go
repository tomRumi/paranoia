package setup_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/setup"
)

// deployPost posts the deploy form as c with the given Origin ("" sends none).
func (s *site) deployPost(c *http.Client, origin string) int {
	req, _ := http.NewRequest("POST", s.srv.URL+"/settings/deploy", strings.NewReader(url.Values{}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Updating is the owner's: anyone else is refused, on the page and on the button, and no request file is written.
func TestDeployPageIsTheOwnersOnly(t *testing.T) {
	req := filepath.Join(t.TempDir(), "request")
	t.Setenv("AO_DEPLOY_REQUEST", req)
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(t.TempDir(), "status.json"))
	s := newSite(t)
	guest := s.client("guest")
	if code, body := s.get(guest, "/settings/deploy"); code != 403 || strings.Contains(body, "Deploy main now") {
		t.Errorf("a member's page: %d", code)
	}
	if code, _ := s.post(guest, "/settings/deploy", url.Values{}); code != 403 {
		t.Errorf("a member's request: %d", code)
	}
	if _, err := os.Stat(req); err == nil {
		t.Error("a refused member wrote the request file")
	}
}

// The owner's page shows the last outcome and the button; the button writes one line (time, owner) to the request file and goes back to the page; a request that does not say it
// comes from this site writes nothing.
func TestDeployRequestWritesTheRequestFileAndShowsTheStatus(t *testing.T) {
	dir := t.TempDir()
	req := filepath.Join(dir, "request")
	status := filepath.Join(t.TempDir(), "status.json")
	t.Setenv("AO_DEPLOY_REQUEST", req)
	t.Setenv("AO_DEPLOY_STATUS", status)
	os.WriteFile(filepath.Join(dir, "updates"), nil, 0o644) // the box's mark: main's read credential is stored (ops/deploy.sh)
	at := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	os.WriteFile(status, []byte(`{"state":"deployed","text":"main abc runs","at":"`+at+`"}`), 0o644)
	s := newSite(t)
	boss := s.client("boss")
	code, body := s.get(boss, "/settings/deploy")
	if code != 200 || !strings.Contains(body, "main abc runs") || !strings.Contains(body, "deployed") || !strings.Contains(body, "Deploy main now") || strings.Contains(body, "waiting for the box") {
		t.Errorf("the owner's page: %d", code)
	}
	if code := s.deployPost(boss, "https://elsewhere.example"); code != 403 {
		t.Errorf("a cross-origin request: %d", code)
	}
	if code := s.deployPost(boss, ""); code != 403 {
		t.Errorf("a request with no origin: %d", code)
	}
	if _, err := os.Stat(req); err == nil {
		t.Fatal("a refused request wrote the request file")
	}
	if code := s.deployPost(boss, s.srv.URL); code != 303 {
		t.Fatalf("the owner's request: %d", code)
	}
	b, err := os.ReadFile(req)
	f := strings.Fields(string(b))
	if err != nil || len(f) != 2 || f[1] != "boss" || !strings.HasSuffix(string(b), "\n") {
		t.Errorf("request file %q: %v", b, err)
	}
	if _, err := time.Parse(time.RFC3339, f[0]); err != nil {
		t.Errorf("the request time: %v", err)
	}
	if _, err := os.Stat(req + ".tmp"); err == nil {
		t.Error("the temporary file was left")
	}
	if _, body := s.get(boss, "/settings/deploy"); !strings.Contains(body, "waiting for the box to start it") {
		t.Error("the page does not say the request waits")
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='deploy.requested'`); n != 1 {
		t.Errorf("%d history rows", n)
	}
}

// Without the request file's directory (every box but production) the page says so, has no button, and a request creates nothing.
func TestDeployPageWithoutTheRequestDirHasNoButton(t *testing.T) {
	req := filepath.Join(t.TempDir(), "missing", "request")
	t.Setenv("AO_DEPLOY_REQUEST", req)
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(t.TempDir(), "status.json"))
	s := newSite(t)
	boss := s.client("boss")
	code, body := s.get(boss, "/settings/deploy")
	if code != 200 || !strings.Contains(body, "Updating from this page is not set up on this instance.") || strings.Contains(body, "Deploy main now") || !strings.Contains(body, "No update has run from this page yet.") {
		t.Errorf("the page: %d", code)
	}
	if code := s.deployPost(boss, s.srv.URL); code != 404 {
		t.Errorf("the request: %d", code)
	}
	if _, err := os.Stat(filepath.Dir(req)); err == nil {
		t.Error("the directory was created")
	}
}

// An install from GitHub: a newer release is shown with its text as characters and a button naming it; the newest, and a GitHub that does not answer or answers an error, have no
// button, and a press then writes nothing.
func TestDeployPageFromGitHub(t *testing.T) {
	commit := strings.Repeat("b", 40)
	tag, status := "v99.0.0", 200
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case status != 200:
			w.WriteHeader(status)
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			json.NewEncoder(w).Encode(map[string]string{"tag_name": tag, "body": `<script>alert(1)</script><img src="https://elsewhere.example/x.png">`})
		default:
			io.WriteString(w, commit)
		}
	}))
	defer gh.Close()
	dir := t.TempDir()
	req := filepath.Join(dir, "request")
	t.Setenv("AO_DEPLOY_REQUEST", req)
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(t.TempDir(), "status.json"))
	t.Setenv("AO_GITHUB_API", gh.URL)
	os.WriteFile(filepath.Join(dir, "updates"), []byte("https://github.com/o/paranoia\n"), 0o644)
	var app *core.Server
	s := newSiteWith(t, func(_ *pgxpool.Pool, d *setup.Deps) { app = d.Core })
	app.Version, app.Revision = "2.5.0", strings.Repeat("a", 40)
	boss := s.client("boss")
	code, body := s.get(boss, "/settings/deploy")
	for _, want := range []string{"2.5.0", "Newer release v99.0.0", "github.com/o/paranoia", "&lt;script&gt;alert(1)&lt;/script&gt;&lt;img src=", "full rights on this server", `name="commit" value="` + commit, "Install v99.0.0"} {
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("newer: %d, no %q", code, want)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, `<img src="https://elsewhere`) || strings.Contains(body, "Forgejo") {
		t.Error("the release's text is markup, or the page speaks of Forgejo")
	}
	if _, body := s.get(boss, "/settings/limits"); !strings.Contains(body, "Install a newer release from GitHub") {
		t.Error("the Setup link box does not speak of GitHub")
	}
	for i, c := range []struct {
		status int
		want   string
	}{{200, "This is the newest release"}, {500, "Could not look at GitHub"}, {0, "GitHub did not answer"}} {
		status = c.status
		app.Version = "2.5." + strconv.Itoa(i+1) // another look, not the remembered one
		tag = "v" + app.Version
		if i == 2 {
			t.Setenv("AO_GITHUB_API", "http://127.0.0.1:1")
		}
		code, body := s.get(boss, "/settings/deploy")
		if code != 200 || !strings.Contains(body, c.want) || !strings.Contains(body, "2.5.") || strings.Contains(body, `id="deploy-go"`) {
			t.Errorf("%s: %d", c.want, code)
		}
		if code := s.deployPost(boss, s.srv.URL); code != 409 && code != 502 {
			t.Errorf("%s: a press answered %d", c.want, code)
		}
		if _, err := os.Stat(req); err == nil {
			t.Fatal("a request was written")
		}
	}
}
