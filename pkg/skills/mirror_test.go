package skills

import (
	"context"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitServer serves the bare repositories under root over http with git's own http-backend (smart http, no network beyond loopback). A non-empty token is required as
// HTTP basic auth (any user, the token as the password: what Forgejo and GitHub take), as a private repository would.
func gitServer(t *testing.T, root, token string) *httptest.Server {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("git is needed:", err)
	}
	h := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			_, pass, ok := r.BasicAuth()
			if !ok || pass != token {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A git skill source is a mirror of the remote: cloned the first time, fetched after (a new commit is seen), exported per commit beside the local source's exports, its
// skills listed and read as plain files only (a symbolic link is left out); a private one takes the token, and a wrong token is refused in words that never carry it.
func TestMirrorFetchExportAndList(t *testing.T) {
	ctx := context.Background()
	remotes := t.TempDir()
	origin := &Store{Script: store(t).Script, Repo: filepath.Join(remotes, "team.git"), Export: filepath.Join(t.TempDir(), "export")}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("a file of the box"), 0o644)
	seedDir := src(t, map[string]string{"review/SKILL.md": "---\nname: review\ndescription: Review a change\n---\nbody\n", "plan/SKILL.md": "---\ndescription: Plan the work\n---\n"})
	os.MkdirAll(filepath.Join(seedDir, "evil"), 0o755)
	if err := os.Symlink(outside, filepath.Join(seedDir, "evil", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	c1, err := origin.Seed(ctx, seedDir)
	if err != nil {
		t.Fatal(err)
	}
	const tok = "s3cr3t-token-value"
	srv := gitServer(t, remotes, tok)
	url := srv.URL + "/team.git"

	s := store(t)
	if _, err := s.Mirror(ctx, "team", url, "main", "wrong-token-value"); err == nil || strings.Contains(err.Error(), "wrong-token-value") || !strings.Contains(err.Error(), "could not be cloned") {
		t.Fatalf("a wrong token: %v", err)
	}
	if _, err := os.Stat(s.MirrorRepo("team")); err == nil {
		t.Fatal("a failed first fetch left a mirror")
	}
	got, err := s.Mirror(ctx, "team", url, "main", tok)
	if err != nil || got != c1 {
		t.Fatalf("mirror: %q %v (want %s)", got, err, c1)
	}
	if cfg, _ := os.ReadFile(filepath.Join(s.MirrorRepo("team"), "config")); strings.Contains(string(cfg), tok) || strings.Contains(string(cfg), "extraHeader") {
		t.Fatalf("the token was written into the mirror's config:\n%s", cfg)
	}
	dir, err := s.ExportAt(ctx, "team", c1)
	if err != nil || dir != filepath.Join(s.Export, "team", c1) {
		t.Fatalf("export: %q %v", dir, err)
	}
	if l := ListPlain(dir); strings.Join(l, ",") != "plan,review" {
		t.Fatalf("the skills of the source: %v (a symbolic link must not be listed)", l)
	}
	if d, err := DescribePlain(dir, "review"); err != nil || d != "Review a change" {
		t.Fatalf("describe: %q %v", d, err)
	}
	if _, err := ReadPlain(dir, "evil"); err == nil {
		t.Fatal("a SKILL.md that is a symbolic link was read")
	}
	if txt, err := ReadPlain(dir, "review"); err != nil || !strings.Contains(txt, "body") {
		t.Fatalf("read: %q %v", txt, err)
	}
	if _, err := s.Mirror(ctx, "team", url, "nosuch", tok); err == nil || !strings.Contains(err.Error(), "has no branch nosuch") {
		t.Fatalf("a missing branch: %v", err)
	}
	c2, _ := origin.Seed(ctx, src(t, map[string]string{"review/SKILL.md": "---\ndescription: Review a change, later\n---\n"}))
	if got, err := s.Mirror(ctx, "team", url, "main", tok); err != nil || got != c2 || c2 == c1 {
		t.Fatalf("the second fetch: %q %v (want %s)", got, err, c2)
	}
	if _, err := s.Mirror(ctx, "team", srv.URL+"/other.git", "main", tok); err == nil || !strings.Contains(err.Error(), "mirrors another address") {
		t.Fatalf("a mirror fetched from another address: %v", err)
	}
	if _, err := s.ExportAt(ctx, "team", strings.Repeat("ab", 20)); err == nil {
		t.Fatal("a commit the mirror does not hold was exported")
	}
	if err := s.DropMirror("team"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.MirrorExport("team")); err == nil {
		t.Fatal("the exports of a dropped source are still there")
	}
	if s.DropMirror("local") == nil {
		t.Fatal("the local source was dropped")
	}
}

// The mirror verb takes http(s) only, and plain http only to this box's loopback: never a path, file://, ssh, or an address with a user in it.
func TestMirrorRefusesAddresses(t *testing.T) {
	ctx, s := context.Background(), store(t)
	bare := t.TempDir()
	for _, u := range []string{bare, "file://" + bare, "ssh://git@example.test/x.git", "http://example.test/x.git", "https://user:pw@example.test/x.git", "ext::sh -c id", "-u"} {
		if _, err := s.Mirror(ctx, "x", u, "main", ""); err == nil || !strings.Contains(err.Error(), "is not an https address") {
			t.Errorf("%s: %v", u, err)
		}
	}
	if _, err := s.Mirror(ctx, "x", "https://example.test/x.git", "-x", ""); err == nil || !strings.Contains(err.Error(), "not a branch name") {
		t.Errorf("a branch that is an option: %v", err)
	}
	if _, err := s.Mirror(ctx, "../x", "https://example.test/x.git", "main", ""); err == nil {
		t.Error("a source name that is a path was taken")
	}
}

// A mirror over the size cap (SKILLS_MIRROR_MAX_MB) is refused and nothing is kept; a remote that redirects is refused, and the redirect target never sees the token (git
// would re-send its extra header there: Fable on #28).
func TestMirrorSizeCapAndNoRedirect(t *testing.T) {
	ctx := context.Background()
	remotes := t.TempDir()
	origin := &Store{Script: store(t).Script, Repo: filepath.Join(remotes, "team.git"), Export: filepath.Join(t.TempDir(), "export")}
	if _, err := origin.Seed(ctx, src(t, map[string]string{"review/SKILL.md": "---\ndescription: r\n---\n"})); err != nil {
		t.Fatal(err)
	}
	const tok = "s3cr3t-token-value"
	target := gitServer(t, remotes, "")
	var leaked []string
	seen := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			leaked = append(leaked, h)
		}
		http.Redirect(w, r, target.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(seen.Close)
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, seen.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(hop.Close)

	s := store(t)
	if _, err := s.Mirror(ctx, "team", hop.URL+"/team.git", "main", tok); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("a redirecting remote was mirrored: %v", err)
	}
	if len(leaked) != 0 {
		t.Fatalf("the redirect target was sent the token: %v", leaked)
	}
	if _, err := os.Stat(s.MirrorRepo("team")); err == nil {
		t.Fatal("a refused redirect left a mirror")
	}

	t.Setenv("SKILLS_MIRROR_MAX_MB", "0")
	if _, err := s.Mirror(ctx, "team", target.URL+"/team.git", "main", ""); err == nil || !strings.Contains(err.Error(), "is larger than 0 MB") {
		t.Fatalf("a mirror over the cap: %v", err)
	}
	if _, err := os.Stat(s.MirrorRepo("team")); err == nil {
		t.Fatal("a mirror over the cap was kept")
	}
	t.Setenv("SKILLS_MIRROR_MAX_MB", "200")
	if _, err := s.Mirror(ctx, "team", target.URL+"/team.git", "main", ""); err != nil {
		t.Fatalf("under the cap: %v", err)
	}
}

// A probe answers the commit of the branch on success; a repository that is not there says git's own message (404), and only a real connection failure says "could not be reached".
func TestProbe(t *testing.T) {
	ctx := context.Background()
	remotes := t.TempDir()
	origin := &Store{Script: store(t).Script, Repo: filepath.Join(remotes, "team.git"), Export: filepath.Join(t.TempDir(), "export")}
	c1, err := origin.Seed(ctx, src(t, map[string]string{"review/SKILL.md": "---\ndescription: Review a change\n---\n"}))
	if err != nil {
		t.Fatal(err)
	}
	srv := gitServer(t, remotes, "")
	s := store(t)
	if got, err := s.Probe(ctx, srv.URL+"/team.git", "main", ""); err != nil || got != c1 {
		t.Fatalf("probe: %q %v (want %s)", got, err, c1)
	}
	if _, err := s.Probe(ctx, srv.URL+"/team.git", "nosuch", ""); err == nil || !strings.Contains(err.Error(), "has no branch nosuch") {
		t.Fatalf("a missing branch: %v", err)
	}
	_, err = s.Probe(ctx, srv.URL+"/missing.git", "main", "")
	if err == nil || strings.Contains(err.Error(), "could not be reached") || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("a missing repository must say git's own words: %v", err)
	}
	srv.Close()
	if _, err := s.Probe(ctx, srv.URL+"/team.git", "main", ""); err == nil || !strings.Contains(err.Error(), "could not be reached") {
		t.Fatalf("a host that does not answer: %v", err)
	}
}
