package image_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/image"
	"agent_orchestrator/web/screens/setup"
)

const d64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const base = "docker.io/library/alpine@sha256:" + d64

type fakeBuilder struct{ started []int64 }

func (f *fakeBuilder) Start(ctx context.Context, project, by int64) (int64, error) {
	f.started = append(f.started, project)
	return 77, nil
}
func (f *fakeBuilder) Log(int64, int64) string { return "" }

type site struct {
	t    *testing.T
	pool *pgxpool.Pool
	srv  *httptest.Server
	slug string
}

func newSite(t *testing.T, b image.Builder) *site {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	for login, role := range map[string]string{"boss": "owner", "guest": "member"} {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash); err != nil {
			t.Fatal(err)
		}
	}
	srv := core.New(pool, 1)
	image.Register(image.Deps{Core: srv, DB: pool, Builds: b, Never: func(context.Context) ([]string, error) { return []string{"site.example.com"}, nil }})
	setup.Register(setup.Deps{Core: srv, DB: pool})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	s := &site{t: t, pool: pool, srv: ts}
	pool.QueryRow(ctx, `SELECT slug FROM ao.projects ORDER BY id LIMIT 1`).Scan(&s.slug)
	return s
}

func (s *site) client(login string) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webtest.PostForm(c, s.srv.URL+"/login", url.Values{"login": {login}, "password": {"a long enough password"}})
	if err != nil || resp.StatusCode != 303 {
		s.t.Fatalf("login %s: %v %v", login, resp, err)
	}
	return c
}

func (s *site) post(c *http.Client, path string, v url.Values) (int, string, string) {
	req, _ := http.NewRequest("POST", s.srv.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Location")
}

func (s *site) count(q string, a ...any) (n int) {
	s.pool.QueryRow(context.Background(), q, a...).Scan(&n)
	return
}

// The recipe is checked when it is saved: a base with no digest, or a build host on the never list, is refused with words and the owner's text stays in the form.
func TestTheRecipeIsCheckedWhenSaved(t *testing.T) {
	s := newSite(t, &fakeBuilder{})
	boss := s.client("boss")
	path := "/projects/" + s.slug + "/environment/image"
	code, body, _ := s.post(boss, path, url.Values{"containerfile": {"FROM debian:12\nRUN true"}, "build_hosts": {"deb.example.org"}, "bases": {base}})
	if code != 422 || !strings.Contains(body, "not one of the declared base images") || !strings.Contains(body, "FROM debian:12") {
		t.Fatalf("undeclared base: %d %s", code, body)
	}
	code, body, _ = s.post(boss, path, url.Values{"containerfile": {"FROM localhost/x@sha256:" + d64}, "bases": {"localhost/x@sha256:" + d64}})
	if code != 422 || !strings.Contains(body, "no localhost") || !strings.Contains(body, "localhost/x@sha256") {
		t.Fatalf("local base: %d %s", code, body)
	}
	code, body, _ = s.post(boss, path, url.Values{"containerfile": {"FROM " + base}, "build_hosts": {"Site.Example.com"}, "bases": {base}})
	if code != 422 || !strings.Contains(body, "on no list") {
		t.Fatalf("never host: %d %s", code, body)
	}
	if n := s.count(`SELECT count(*) FROM ao.project_image_versions`); n != 0 {
		t.Fatalf("a refused recipe was saved: %d versions", n)
	}
	code, _, loc := s.post(boss, path, url.Values{"containerfile": {"FROM " + base}, "build_hosts": {"deb.example.org"}, "bases": {base}})
	if code != 303 || !strings.Contains(loc, "saved=1") {
		t.Fatalf("good recipe: %d %s", code, loc)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='project.image.saved'`); n != 1 {
		t.Fatalf("history rows %d", n)
	}
}

// Save and build saves the version and starts a build of it; only the owner may do either.
func TestSaveAndBuildIsTheOwners(t *testing.T) {
	b := &fakeBuilder{}
	s := newSite(t, b)
	path := "/projects/" + s.slug + "/environment/image"
	form := url.Values{"containerfile": {"FROM " + base}, "bases": {base}, "action": {"build"}}
	if code, _, _ := s.post(s.client("guest"), path, form); code != 403 || len(b.started) != 0 {
		t.Fatalf("guest: %d, started %v", code, b.started)
	}
	code, _, loc := s.post(s.client("boss"), path, form)
	if code != 303 || loc != path+"/builds/77" || len(b.started) != 1 {
		t.Fatalf("owner: %d %s started %v", code, loc, b.started)
	}
}

// S8: "Pin this build" is the owner's; the page offers it only on an ok build that is not pinned and whose image is there.
func TestPinThisBuildIsTheOwners(t *testing.T) {
	s := newSite(t, &fakeBuilder{})
	ctx := context.Background()
	var pid, v, b1, b2, owner int64
	s.pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, s.slug).Scan(&pid)
	s.pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	s.pool.QueryRow(ctx, `INSERT INTO ao.project_image_versions(project_id,version,containerfile,bases,sha,created_by) VALUES ($1,1,'FROM x','{}','s',$2) RETURNING id`, pid, owner).Scan(&v)
	for i, p := range []*int64{&b1, &b2} {
		s.pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,status,image_ref,image_digest,minutes,memory,cpus,pids,created_by,ended_at) VALUES ($1,$2,'ok',$4,'sha256:`+d64+`',1,'1g',1,64,$3,now()) RETURNING id`, pid, v, owner, fmt.Sprintf("localhost/x:%d", i+1)).Scan(p)
	}
	if _, err := store.PinProjectImage(ctx, s.pool, pid, b2, owner, "test"); err != nil { // the env holds b2's image: b2 is pinned (0707)
		t.Fatal(err)
	}
	path := fmt.Sprintf("/projects/%s/environment/image/builds/%d/pin", s.slug, b1)
	if code, _, _ := s.post(s.client("guest"), path, url.Values{}); code != 403 {
		t.Fatalf("guest: %d", code)
	}
	if code, _, _ := s.post(s.client("boss"), path, url.Values{}); code != 303 || s.count(`SELECT count(*) FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.project_id=$1 AND ev.image_ref='localhost/x:1'`, pid) != 1 {
		t.Fatalf("owner: %d", code)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='project.image.pinned'`); n != 1 {
		t.Fatalf("history rows %d", n)
	}
}

// The build limits are the owner's, on the Limits page, checked by the one rule (imagebuild.Limits.Check); the disk limit with them (0706, seeded 20 GiB).
func TestBuildLimitsAreOnTheLimitsPage(t *testing.T) {
	s := newSite(t, nil)
	boss := s.client("boss")
	if code, body, _ := s.post(boss, "/settings/build-limits", url.Values{"image_build_minutes": {"0"}, "image_build_memory": {"4g"}, "image_build_cpus": {"2"}, "image_build_pids": {"1024"}, "image_build_disk_gib": {"20"}}); code != 422 || !strings.Contains(body, "1 to 240") {
		t.Fatalf("0 minutes: %d %s", code, body)
	}
	if code, _, _ := s.post(boss, "/settings/build-limits", url.Values{"image_build_minutes": {"45"}, "image_build_memory": {"6G"}, "image_build_cpus": {"1.5"}, "image_build_pids": {"2048"}, "image_build_disk_gib": {"0"}}); code != 422 {
		t.Fatalf("0 GiB disk: %d", code)
	}
	if code, _, _ := s.post(boss, "/settings/build-limits", url.Values{"image_build_minutes": {"45"}, "image_build_memory": {"6G"}, "image_build_cpus": {"1.5"}, "image_build_pids": {"2048"}, "image_build_disk_gib": {"30"}}); code != 200 {
		t.Fatalf("save: %d", code)
	}
	var min, disk int
	var mem string
	s.pool.QueryRow(context.Background(), `SELECT (SELECT (value#>>'{}')::int FROM ao.settings WHERE key='image_build_minutes'), (SELECT value#>>'{}' FROM ao.settings WHERE key='image_build_memory'),
		(SELECT (value#>>'{}')::int FROM ao.settings WHERE key='image_build_disk_gib')`).Scan(&min, &mem, &disk)
	if min != 45 || mem != "6g" || disk != 30 {
		t.Fatalf("stored %d %q %d", min, mem, disk)
	}
}

// A host the proxy refused to a build is on its page in words, from the product's own record (not the log): "Refused by the proxy: <host> is not in this build's hosts (N times)".
func TestTheBuildPageShowsWhatTheProxyRefused(t *testing.T) {
	s := newSite(t, &fakeBuilder{})
	ctx := context.Background()
	var pid, v, b, owner int64
	s.pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, s.slug).Scan(&pid)
	s.pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	s.pool.QueryRow(ctx, `INSERT INTO ao.project_image_versions(project_id,version,containerfile,bases,sha,created_by) VALUES ($1,1,'FROM x','{}','s',$2) RETURNING id`, pid, owner).Scan(&v)
	s.pool.QueryRow(ctx, `INSERT INTO ao.project_image_builds(project_id,version_id,image_ref,minutes,memory,cpus,pids,created_by) VALUES ($1,$2,'localhost/x:1',1,'1g',1,64,$3) RETURNING id`, pid, v, owner).Scan(&b)
	get := func() string {
		resp, err := s.client("boss").Get(fmt.Sprintf("%s/projects/%s/environment/image/builds/%d", s.srv.URL, s.slug, b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	if strings.Contains(get(), "Refused by the proxy") {
		t.Fatal("a build the proxy refused nothing shows a refusal")
	}
	s.pool.Exec(ctx, `INSERT INTO ao.egress_hosts(run_id,build_id,day,host,requests,refused,first_seen,last_seen) VALUES (0,$1,current_date,'evil.example.org',3,3,now(),now()),(0,$1,current_date,'ok.example.org',4,0,now(),now())`, b)
	body := get()
	if !strings.Contains(body, "evil.example.org</span> is not in this build's hosts (3 times)") || strings.Contains(body, "ok.example.org") {
		t.Fatalf("the page does not say what was refused:\n%s", body)
	}
}

// Journey 3, step 3.7 (run b): Retry on the readiness finding "the image could not be built" builds again. A project that has no recipe yet is given the default one (the runtime stack,
// nothing of its own: what the Image page shows) first; the owner's only.
func TestRetryBuildsTheDefaultRecipeAgain(t *testing.T) {
	b := &fakeBuilder{}
	s := newSite(t, b)
	path := "/projects/" + s.slug + "/environment/image/retry"
	if code, _, _ := s.post(s.client("guest"), path, url.Values{}); code != 403 || len(b.started) != 0 {
		t.Fatalf("guest: %d, builds started %v", code, b.started)
	}
	code, _, loc := s.post(s.client("boss"), path, url.Values{})
	if code != 303 || !strings.HasSuffix(loc, "/builds/77") || len(b.started) != 1 {
		t.Fatalf("owner: %d %q, builds started %v", code, loc, b.started)
	}
	if n := s.count(`SELECT count(*) FROM ao.project_image_versions v JOIN ao.projects p ON p.id=v.project_id WHERE p.slug=$1 AND v.stack='runtime'`, s.slug); n != 1 {
		t.Fatalf("the default recipe was not saved: %d versions", n)
	}
	if code, _, _ = s.post(s.client("boss"), path, url.Values{}); code != 303 || len(b.started) != 2 || s.count(`SELECT count(*) FROM ao.project_image_versions`) != 1 {
		t.Fatalf("a second Retry saved another recipe or did not build: %d %v", code, b.started)
	}
}
