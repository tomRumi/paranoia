package setup_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/setup"
)

// skillsSite is the app with the Setup screens and a real skills store (ops/skills/skills.sh on a bare repository in a temp dir) holding one skill, alpha.
func skillsSite(t *testing.T) (*site, *skills.Store) {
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
	d := t.TempDir()
	script, _ := filepath.Abs("../../../ops/skills/skills.sh")
	st := &skills.Store{Script: script, Repo: filepath.Join(d, "skills.git"), Export: filepath.Join(d, "export")}
	src := filepath.Join(d, "src", "alpha")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: alpha\ndescription: Does the alpha thing\n---\nold body\n"), 0o644)
	if _, err := st.Seed(ctx, filepath.Dir(src)); err != nil {
		t.Fatal(err)
	}
	srv := core.New(pool, 1)
	setup.Register(setup.Deps{Core: srv, DB: pool, Skills: st})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &site{t: t, pool: pool, srv: ts}, st
}

// R46 item 2: the old Skills list answers 308 to the skill source local's page (design v3 M3 §2.4), which lists the skills on main; a skill's page is the instructions editor with its SKILL.md; the owner's save is a new commit on main (version 2, by him, a
// history row), a member is refused, and a save that changes nothing is refused in words.
func TestASkillIsEditedOnTheSkillsPageAndSavedAsANewVersion(t *testing.T) {
	s, st := skillsSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	if code, _ := s.get(boss, "/skills"); code != http.StatusPermanentRedirect {
		t.Fatalf("the old list answers 308 to the skill source local: %d", code)
	}
	code, page := s.get(boss, "/skills/alpha")
	if code != 200 || !strings.Contains(page, `<textarea class="form-control font-monospace" id="instructions" name="instructions"`) || !strings.Contains(page, "old body") || !strings.Contains(page, "version 1") {
		t.Fatalf("the skill's page is the editor with its text: %d\n%s", code, page)
	}
	text := "---\nname: alpha\ndescription: Does the alpha thing better\n---\nnew body\n"
	if code, _ := s.post(guest, "/skills/alpha", url.Values{"instructions": {text}}); code != 403 {
		t.Fatalf("a member is refused: %d", code)
	}
	if code, body := s.post(boss, "/skills/alpha", url.Values{"instructions": {text}}); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	dir, _, err := st.Mount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "alpha", "SKILL.md")); string(b) != text {
		t.Fatalf("main's head holds the saved text: %q", b)
	}
	if vs, _ := st.Versions(context.Background(), "alpha"); len(vs) != 2 || vs[0].Who != "boss" {
		t.Fatalf("two versions, the new one by boss: %+v", vs)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='skill.saved' AND summary LIKE 'skill alpha saved (version 2%'`); n != 1 {
		t.Fatal("a history row says it")
	}
	if _, page := s.get(boss, "/skills/alpha?saved=2"); !strings.Contains(page, "version 2") || !strings.Contains(page, "boss") {
		t.Fatalf("the page shows version 2 and who saved it:\n%s", page)
	}
	if code, body := s.post(boss, "/skills/alpha", url.Values{"instructions": {text}}); code != 422 || !strings.Contains(body, "Nothing changed") {
		t.Fatalf("the same text again is refused: %d %s", code, body)
	}
	if code, _ := s.get(boss, "/skills/nosuch"); code != 404 {
		t.Fatalf("a skill main does not hold: %d", code)
	}
}
