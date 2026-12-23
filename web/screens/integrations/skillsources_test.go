package integrations_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/skills"
)

var (
	headLocal = strings.Repeat("1", 40)
	headAcc   = strings.Repeat("a", 40)
)

// skillsStore is the box's skills store as the service sees it: local's main has two skills, the fixture repository (with the bot's token) two others.
type skillsStore struct {
	mu      sync.Mutex
	mirrors []string // name#token
	probes  []string // url#token
	dropped []string
}

func newSkillsStore() *skillsStore { return &skillsStore{} }

const accURL = "http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git"

func (s *skillsStore) LocalHead(context.Context) (string, error) { return headLocal, nil }
func (s *skillsStore) Mirror(_ context.Context, name, u, ref, token string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mirrors = append(s.mirrors, name+"#"+token)
	if u != accURL || token != "bot-token" {
		return "", errors.New(u + " could not be cloned: Authentication failed")
	}
	return headAcc, nil
}
func (s *skillsStore) Probe(_ context.Context, u, ref, token string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.probes = append(s.probes, u+"#"+token)
	if u != accURL || token != "bot-token" {
		return "", errors.New("probe: " + u + " could not be reached")
	}
	return headAcc, nil
}
func (s *skillsStore) Export(_ context.Context, source, commit string) (string, error) {
	return "/x/" + commit, nil
}
func (s *skillsStore) Skills(dir string) []domain.Skill {
	if strings.HasSuffix(dir, headAcc) {
		return []domain.Skill{{Name: "acc-greet", Description: "Greets the acceptance run"}, {Name: "acc-review", Description: "Reviews <the> change"}}
	}
	return []domain.Skill{{Name: "engine-hardening", Description: "Prove an engine"}, {Name: "sw-dev", Description: "Fix the cause"}}
}
func (s *skillsStore) Read(dir, name string) (string, error) {
	return "---\ndescription: x\n---\n<script>alert(1)</script> body of " + name, nil
}
func (s *skillsStore) Drop(name string) error { s.dropped = append(s.dropped, name); return nil }

type tokens struct {
	mu    sync.Mutex
	asked []string
	value string
}

func (b *tokens) SkillSourceToken(_ context.Context, name string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, name)
	return b.value, nil
}

func card(page, name string) string {
	i := strings.Index(page, `data-skill-source="`+name+`"`)
	if i < 0 {
		return ""
	}
	return page[i:min(len(page), i+1500)]
}

// The local source is listed with the box's skills and its commit, read only, linking to the Skills page's editor; the owner adds the fixture repository with a tool
// credential from the picker, it is fetched and its skills listed with their descriptions; its SKILL.md is shown escaped; a member sees no credential name and no form.
func TestSkillSourcesLocalAndAGitSource(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	s.declare(t, "acc-skills-token", "", domain.ClassTool, "value")
	s.declare(t, "gh", "", domain.ClassFile, "value")
	s.declare(t, "demo-token", "demo", domain.ClassTool, "value")
	page := s.get(t, boss, "/integrations/skills")
	local := card(page, "local")
	if !strings.Contains(local, "skills.git on this box") || !strings.Contains(local, headLocal[:12]) || !strings.Contains(local, "2 skills") || strings.Contains(local, "data-fetch") {
		t.Fatalf("the local card:\n%s", local)
	}
	if !strings.Contains(page, `<option value="credentials/acc-skills-token/value">`) || strings.Contains(page, "credentials/gh/value") || strings.Contains(page, "projects/demo/demo-token") {
		t.Fatalf("the credential picker offers shared tool credentials only:\n%s", page)
	}
	lp := s.get(t, boss, "/integrations/skills/local")
	if !strings.Contains(lp, `href="/skills/sw-dev"`) || !strings.Contains(lp, "Fix the cause") || strings.Contains(lp, "src-fetch-now") || strings.Contains(lp, "src-remove") {
		t.Fatalf("the local source's page:\n%s", lp)
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/skills", url.Values{"name": {"acc"}, "url": {accURL}, "ref": {"main"}, "cred": {"credentials/acc-skills-token/value"}}, true)
	if code != 303 || loc != "/integrations/skills/acc?done=added" {
		t.Fatalf("add: %d %s", code, loc)
	}
	if len(s.tok.asked) != 1 || s.tok.asked[0] != "acc" || s.sk.mirrors[0] != "acc#bot-token" {
		t.Fatalf("the fetch: asked %v, mirrored %v", s.tok.asked, s.sk.mirrors)
	}
	acc := s.get(t, boss, "/integrations/skills/acc")
	if !strings.Contains(acc, `data-skill="acc-greet"`) || !strings.Contains(acc, "Reviews &lt;the&gt; change") || !strings.Contains(acc, "2 skills") || !strings.Contains(acc, `data-cred>acc-skills-token</span>`) || strings.Contains(acc, "credentials/acc-skills-token/value</span>") ||
		!strings.Contains(acc, "Fetched branch main at commit aaaaaaaaaaaa: 2 skills.") || !strings.Contains(acc, `href="/integrations/skills/acc/acc-greet"`) {
		t.Fatalf("the source's page:\n%s", acc)
	}
	sk := s.get(t, boss, "/integrations/skills/acc/acc-review")
	if strings.Contains(sk, "<script>alert") || !strings.Contains(sk, "&lt;script&gt;") || !strings.Contains(sk, "acc/acc-review") {
		t.Fatalf("a remote SKILL.md must be shown escaped:\n%s", sk)
	}
	if code, _, loc := s.send(t, boss, "GET", "/integrations/skills/local/sw-dev", nil, false); code != 303 || loc != "/skills/sw-dev" {
		t.Fatalf("a local skill opens in the editor: %d %s", code, loc)
	}
	gp := s.get(t, guest, "/integrations/skills/acc")
	if strings.Contains(gp, "credentials/acc-skills-token") || !strings.Contains(gp, "a credential") || strings.Contains(gp, "src-fetch-now") {
		t.Fatalf("a member's view:\n%s", gp)
	}
	if gl := s.get(t, guest, "/integrations/skills"); strings.Contains(gl, `id="src-form"`) {
		t.Fatal("a member is shown the add form")
	}
	for _, p := range []string{"/integrations/skills", "/integrations/skills/fetch", "/integrations/skills/remove"} {
		if code, _, _ := s.send(t, guest, "POST", p, url.Values{"name": {"acc"}, "url": {accURL}}, true); code != 403 {
			t.Errorf("a member's POST %s: %d", p, code)
		}
		if code, _, _ := s.send(t, boss, "POST", p, url.Values{"name": {"acc2"}, "url": {accURL}}, false); code != 403 {
			t.Errorf("the owner's POST %s from another site: %d", p, code)
		}
	}
}

// A source the rule refuses is said on the form, which keeps what was typed; a source that does not answer is kept, its page says why; Fetch now runs again; Remove is
// refused while a project lists one of its skills, and then goes.
func TestSkillSourcesRefusalsFetchAndRemove(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	code, body, _ := s.send(t, boss, "POST", "/integrations/skills", url.Values{"name": {"team"}, "url": {"file:///srv/skills.git"}, "ref": {"main"}}, true)
	if code != 422 || !strings.Contains(body, "https only") || !strings.Contains(body, `value="team"`) || !strings.Contains(body, "file:///srv/skills.git") {
		t.Fatalf("a file address: %d\n%s", code, body)
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/skills", url.Values{"name": {"team"}, "url": {"https://git.example.test/team/skills.git"}, "ref": {"main"}}, true)
	if code != 303 || loc != "/integrations/skills/team" {
		t.Fatalf("an unreachable source is kept: %d %s", code, loc)
	}
	tp := s.get(t, boss, "/integrations/skills/team")
	if !strings.Contains(tp, "could not be cloned") || strings.Contains(tp, "Not fetched yet") || strings.Contains(tp, `id="src-fetch"`) { // the raw text is behind Details; "not fetched yet" would contradict the failure; a plain visit has no banner, the row says it
		t.Fatalf("the unreachable source's page:\n%s", tp)
	}
	fixes := strings.Count(tp, "data-fix")
	if fixes == 0 || strings.Count(tp, "data-detail") != 1 {
		t.Fatalf("the row says it, once, with its fixes and Details (%d fixes):\n%s", fixes, tp)
	}
	if code, _, loc := s.send(t, boss, "POST", "/integrations/skills/fetch", url.Values{"name": {"team"}}, true); code != 303 || loc != "/integrations/skills/team?done=fetched" {
		t.Fatalf("fetch now: %d %s", code, loc)
	}
	// right after the press the banner is the outcome and the row points to it: the sentence, its fix links and Details appear once on the page
	fp := s.get(t, boss, "/integrations/skills/team?done=fetched")
	if !strings.Contains(fp, `id="src-fetch"`) || !strings.Contains(fp, "as said above") || strings.Count(fp, "data-fix") != fixes || strings.Count(fp, "data-detail") != 1 || strings.Contains(fp, "Fetched.") {
		t.Fatalf("a failed press says it once, in the banner:\n%s", fp)
	}
	s.skill("demo", "team/review", "sw-dev")
	if code, _, _ := s.send(t, boss, "POST", "/integrations/skills/remove", url.Values{"name": {"local"}}, true); code != 409 {
		t.Fatalf("removing local: %d", code)
	}
	_, dlg, _ := s.send(t, boss, "GET", "/integrations/remove?kind=skill_source&name=team", nil, true)
	if !strings.Contains(dlg, `href="/projects/demo/settings"`) || !strings.Contains(dlg, "will be released") || strings.Contains(dlg, "disabled") {
		t.Fatalf("the dialog of a listed source:\n%s", dlg)
	}
	if code, _, loc := s.send(t, boss, "POST", "/integrations/skills/remove", url.Values{"name": {"team"}}, true); code != 303 || loc != "/integrations/skills?done=removed" || len(s.sk.dropped) != 1 {
		t.Fatalf("remove: %d %s %v", code, loc, s.sk.dropped)
	}
	if lp := s.get(t, boss, "/integrations/skills/local"); !strings.Contains(lp, `href="/projects/demo/settings"`) || strings.Contains(lp, "team/review") {
		t.Fatalf("the local skill sw-dev is still listed by project demo, and the removed source's skill is not:\n%s", lp)
	}
}

// New skill on the local source's page saves it as a commit in the owner's name, a run's mount has it, and a refusal keeps what was typed; a member and another site may not.
func TestANewSkillOnTheLocalSourcesPage(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	const path = "/integrations/skills/new"
	if _, err := s.local.Seed(context.Background(), t.TempDir()); err != nil { // an install's repository is made by its first seed
		t.Fatal(err)
	}
	if page := s.get(t, boss, "/integrations/skills/local"); !strings.Contains(page, `action="`+path+`"`) {
		t.Fatalf("no New skill form:\n%s", page)
	}
	if page := s.get(t, guest, "/integrations/skills/local"); strings.Contains(page, `action="`+path+`"`) {
		t.Fatal("a member is shown the form")
	}
	form := url.Values{"name": {"shop-rules"}, "text": {"---\r\ndescription: How the shop is tested\r\n---\r\nbody\r\n"}}
	if code, _, _ := s.send(t, guest, "POST", path, form, true); code != 403 {
		t.Errorf("a member: %d", code)
	}
	if code, _, _ := s.send(t, boss, "POST", path, form, false); code != 403 {
		t.Errorf("from another site: %d", code)
	}
	if code, body, loc := s.send(t, boss, "POST", path, form, true); code != 303 || loc != "/skills/shop-rules?saved=1" {
		t.Fatalf("save: %d %s\n%s", code, loc, body)
	}
	dir, _, err := s.local.Mount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, d, err := skills.Describe(dir, "shop-rules"); err != nil || d != "How the shop is tested" {
		t.Fatalf("a run's /skills: %q %v", d, err)
	}
	if v, err := s.local.Versions(context.Background(), "shop-rules"); err != nil || len(v) != 1 || v[0].Who != "boss" {
		t.Fatalf("the commit: %+v %v", v, err)
	}
	if code, body, _ := s.send(t, boss, "POST", path, url.Values{"name": {"undescribed"}, "text": {"---\r\ndescription: \r\n---\r\ntyped words"}}, true); code != 422 || !strings.Contains(body, "has no description") || !strings.Contains(body, "typed words\n</textarea>") && !strings.Contains(body, "typed words</textarea>") {
		t.Errorf("no description: %d\n%s", code, body)
	}
	for name, want := range map[string]string{"shop-rules": "already", "Bad Name": "not a name"} {
		code, body, _ := s.send(t, boss, "POST", path, url.Values{"name": {name}, "text": {"typed words"}}, true)
		if code != 422 || !strings.Contains(body, want) || !strings.Contains(body, "typed words</textarea>") {
			t.Errorf("%s: %d\n%s", name, code, body)
		}
	}
}
