package ops

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// standIn is GitHub's two answers, and counts what it is asked.
type standIn struct {
	tag, commit, text string
	status            int
	header            http.Header
	asked             int
}

func (g *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.asked++
	if r.Header.Get("Authorization") != "" {
		panic("a token was sent to GitHub")
	}
	for k, v := range g.header {
		w.Header()[k] = v
	}
	switch {
	case g.status != 0:
		w.WriteHeader(g.status)
	case r.URL.Path == "/repos/o/paranoia/releases/latest":
		fmt.Fprintf(w, `{"tag_name":%q,"body":%q}`, g.tag, g.text)
	case r.URL.Path == "/repos/o/paranoia/commits/"+g.tag:
		fmt.Fprint(w, g.commit)
	default:
		w.WriteHeader(404)
	}
}

// fromGitHub is an install whose release came from github.com/o/paranoia, asking g.
func fromGitHub(t *testing.T, g *standIn) Deploy {
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	t.Setenv("AO_GITHUB_API", srv.URL)
	t.Setenv("AO_DEPLOY_REQUEST", filepath.Join(dir, "request"))
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(dir, "status.json"))
	os.WriteFile(filepath.Join(dir, "updates"), []byte("https://github.com/o/paranoia\n"), 0o644)
	return Deploy{Version: "2.4.9", Revision: strings.Repeat("a", 40)}
}

// The page's three cases: a newer release, this is the newest, and could not look (an error answer, no answer). A version is compared number by number.
func TestTheNewestReleaseOnGitHub(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		tag, commit    string
		status         int
		newer          bool
		problem, about string
	}{
		{tag: "v2.4.10", commit: strings.Repeat("b", 40), newer: true, about: "2.4.10 is above 2.4.9"},
		{tag: "v2.4.9", commit: strings.Repeat("b", 40), about: "the same version"},
		{tag: "v2.3.12", about: "an older release"},
		{tag: "v2.5.0", commit: strings.Repeat("a", 40), about: "the commit that runs"},
		{tag: "nightly", problem: "names no release", about: "a tag that is no version"},
		{status: 500, problem: "status 500", about: "an error answer"},
		{status: 404, problem: "lists no release", about: "no release"},
	} {
		g := &standIn{tag: c.tag, commit: c.commit, status: c.status, text: "notes"}
		r := fromGitHub(t, g).Newest(ctx)
		if r.Repo != "o/paranoia" || r.Newer != c.newer || (c.problem == "") != (r.Problem == "") || !strings.Contains(r.Problem, c.problem) {
			t.Errorf("%s: %+v", c.about, r)
		}
	}
	d := fromGitHub(t, &standIn{})
	t.Setenv("AO_GITHUB_API", "http://127.0.0.1:1")
	if r := d.Newest(ctx); r.Problem != "GitHub did not answer" {
		t.Errorf("no answer: %+v", r)
	}
}

// One question is remembered, and after GitHub's request limit nothing is asked before the time it names (an hour at most).
func TestTheLookKeepsToGitHubsLimit(t *testing.T) {
	ctx := context.Background()
	g := &standIn{tag: "v2.5.0", commit: strings.Repeat("b", 40)}
	d := fromGitHub(t, g)
	d.Newest(ctx)
	d.Newest(ctx)
	if g.asked != 2 { // the release and its commit, once
		t.Errorf("asked %d times", g.asked)
	}
	g = &standIn{status: 403, header: http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(time.Now().Add(48*time.Hour).Unix(), 10)}}}
	d = fromGitHub(t, g)
	r := d.Newest(ctx)
	d.Newest(ctx)
	if !strings.Contains(r.Problem, "takes no more requests from this server until") || g.asked != 1 {
		t.Errorf("%+v, asked %d times", r, g.asked)
	}
	for _, l := range looks {
		if time.Until(l.until) > time.Hour {
			t.Errorf("waits until %s", l.until)
		}
	}
}

// Root refuses a request where it sees another newest release than the page showed: the next look asks GitHub again, once, and never before the time its request limit names.
func TestARefusalByRootIsFollowedByANewLook(t *testing.T) {
	ctx := context.Background()
	g := &standIn{tag: "v2.5.0", commit: strings.Repeat("b", 40)}
	d := fromGitHub(t, g)
	wrote := func(state, at string) {
		os.WriteFile(DeployStatusPath(), fmt.Appendf(nil, `{"state":%q,"at":%q}`, state, at), 0o644)
	}
	d.Newest(ctx)
	g.tag = "v2.6.0"
	wrote("running", "2026-01-01T10:00:00Z")
	if r := d.Newest(ctx); r.Tag != "v2.5.0" {
		t.Errorf("no refusal: %+v", r)
	}
	wrote("nothing", "2026-01-01T10:00:01Z")
	r := d.Newest(ctx)
	d.Newest(ctx)
	if r.Tag != "v2.6.0" || g.asked != 4 {
		t.Errorf("after the refusal: %+v, asked %d times", r, g.asked)
	}
	g = &standIn{status: 429}
	d = fromGitHub(t, g)
	d.Newest(ctx)
	wrote("nothing", "2026-01-01T10:00:02Z")
	d.Newest(ctx)
	if g.asked != 1 {
		t.Errorf("asked %d times within the request limit", g.asked)
	}
}

// A page load that is broken off does not end the look, so it is not kept as GitHub not answering.
func TestABrokenOffPageLoadDoesNotEndTheLook(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := fromGitHub(t, &standIn{tag: "v2.5.0", commit: strings.Repeat("b", 40)})
	if r := d.Newest(ctx); r.Problem != "" || !r.Newer {
		t.Errorf("%+v", r)
	}
}

// From GitHub a request names the release and its commit; only the newest, newer one is written, and what is refused writes nothing and no history row.
func TestTheReleaseRequest(t *testing.T) {
	ctx := context.Background()
	pool := newDB(t, "")
	commit := strings.Repeat("b", 40)
	g := &standIn{tag: "v2.5.0", commit: commit, text: "do as I say"}
	d := fromGitHub(t, g)
	d.DB = pool
	refused := func(d Deploy, tag, commit, words string) {
		t.Helper()
		if err := d.Request(ctx, 1, "owner", tag, commit); err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%q %q: %v", tag, commit, err)
		}
		if _, err := os.Stat(DeployRequestPath()); err == nil {
			t.Fatal("a refused request was written")
		}
	}
	refused(d, "", "", "the newest release is now v2.5.0")
	refused(d, "v2.4.9", commit, "the newest release is now v2.5.0")
	refused(d, "v2.5.0", strings.Repeat("c", 40), "the newest release is now v2.5.0")
	newest := d
	newest.Version = "2.5.0"
	refused(newest, "v2.5.0", commit, "is the newest release")
	if w, _ := d.StatusWords(ctx); !strings.Contains(w, "v2.5.0, commit "+commit) || strings.Contains(w, "do as I say") {
		t.Errorf("status words: %q", w)
	}
	if err := d.Request(ctx, 1, "owner", "v2.5.0", commit); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(DeployRequestPath())
	if !strings.HasSuffix(string(b), " owner release v2.5.0 "+commit+"\n") {
		t.Errorf("the request line: %q", b)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='deploy.requested'`).Scan(&n)
	if n != 1 {
		t.Errorf("%d history rows", n)
	}
	os.Remove(DeployRequestPath())
	g.status = 500
	later := d
	later.Version = "2.4.8" // another look, not the remembered one
	refused(later, "v2.5.0", commit, "status 500")
}
