package integrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

// fakeSkills is the skills store: each source's commits, each a set of skills (name -> description), and the remote's current head per address.
type fakeSkills struct {
	local   string
	commits map[string]map[string]string // commit -> skill -> description
	remote  map[string]string            // url -> the commit its branch main is at
	needs   map[string]string            // url -> the token it takes ("" = public)
	mirrors []string                     // name@url#token of each Mirror call
	probes  []string                     // url#token of each Probe call
	dropped []string
}

func (f *fakeSkills) LocalHead(context.Context) (string, error) { return f.local, nil }

func (f *fakeSkills) Mirror(_ context.Context, name, url, ref, token string) (string, error) {
	f.mirrors = append(f.mirrors, name+"@"+url+"#"+token)
	c, ok := f.remote[url]
	switch {
	case !ok:
		return "", errors.New("mirror: " + url + " could not be cloned")
	case f.needs[url] != token:
		return "", errors.New("mirror: " + url + " could not be cloned (authentication failed)")
	case ref != "main":
		return "", errors.New("mirror: " + url + " has no branch " + ref)
	}
	return c, nil
}

func (f *fakeSkills) Probe(_ context.Context, url, ref, token string) (string, error) {
	f.probes = append(f.probes, url+"#"+token)
	c, ok := f.remote[url]
	switch {
	case !ok:
		return "", errors.New("probe: " + url + " could not be reached")
	case f.needs[url] != token:
		return "", errors.New("probe: " + url + " could not be reached (authentication failed)")
	}
	return c, nil
}

func (f *fakeSkills) Export(_ context.Context, source, commit string) (string, error) {
	if _, ok := f.commits[commit]; !ok {
		return "", errors.New("no such commit")
	}
	return "/export/" + source + "/" + commit, nil
}

func (f *fakeSkills) Skills(dir string) []domain.Skill {
	c := dir[strings.LastIndex(dir, "/")+1:]
	var out []domain.Skill
	for _, n := range []string{"alpha", "beta", "review", "sw-dev"} { // sorted, as the store lists
		if d, ok := f.commits[c][n]; ok {
			out = append(out, domain.Skill{Name: n, Description: d, Path: "/skills/" + n + "/SKILL.md"})
		}
	}
	return out
}

func (f *fakeSkills) Read(dir, name string) (string, error) { return "# " + name + " of " + dir, nil }
func (f *fakeSkills) Drop(name string) error                { f.dropped = append(f.dropped, name); return nil }

type fakeTokens struct {
	asked []string
	value string
}

func (b *fakeTokens) SkillSourceToken(_ context.Context, name string) (string, error) {
	b.asked = append(b.asked, name)
	return b.value, nil
}

var (
	cLocal = strings.Repeat("1", 40)
	cTeam1 = strings.Repeat("a", 40)
	cTeam2 = strings.Repeat("b", 40)
)

func newSources(t *testing.T) (*memfake.Store, *integrations.SkillSources, *fakeSkills, *fakeTokens, *integrations.Credentials) {
	s, _, creds := newCreds(t)
	fs := &fakeSkills{local: cLocal, commits: map[string]map[string]string{cLocal: {"sw-dev": "Fix the cause", "alpha": "A"}, cTeam1: {"review": "Review a change", "beta": "B"}, cTeam2: {"review": "Review, later"}},
		remote: map[string]string{"https://git.example.test/team/skills.git": cTeam1, "http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git": cTeam1},
		needs:  map[string]string{"http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git": "bot-token"}}
	tb := &fakeTokens{value: "bot-token"}
	return s, &integrations.SkillSources{UoW: s, Store: fs, Broker: tb, Credentials: creds, Now: func() time.Time { return time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC) }}, fs, tb, creds
}

// The local source lists the skills of skills.git's main as runs mount them; a public git source is added, fetched (the reachability check) and its skills listed; a second
// fetch follows the branch.
func TestSkillSourcesLocalAndAPublicSource(t *testing.T) {
	s, svc, fs, tb, _ := newSources(t)
	l, err := svc.List(ctx)
	if err != nil || len(l) != 1 || l[0].Source.Name != "local" || l[0].Head != cLocal || len(l[0].Skills) != 2 || l[0].Skills[1].Name != "sw-dev" || l[0].Skills[1].Source != "local" || l[0].Words != "" {
		t.Fatalf("local: %v %+v", err, l)
	}
	a, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "", "")
	if err != nil || !a.Fetch.OK || a.Fetch.Text != "Fetched branch main at commit aaaaaaaaaaaa: 2 skills." || a.Source.Ref != "main" {
		t.Fatalf("add: %v %+v", err, a)
	}
	if len(tb.asked) != 0 || fs.mirrors[0] != "team@https://git.example.test/team/skills.git#" {
		t.Fatalf("a public source asked the broker %v, mirrored %v", tb.asked, fs.mirrors)
	}
	if h, _ := s.Read().History().Recent(ctx, 1); len(h) != 1 || h[0].Action != "skillsource.added" || !strings.Contains(h[0].Summary, "no credential") || h[0].Link != "/integrations/skills/team" {
		t.Fatalf("history: %+v", h)
	}
	g, err := svc.Get(ctx, "team")
	if err != nil || g.Head != cTeam1 || len(g.Skills) != 2 || g.Skills[0].Name != "beta" || g.Skills[1].Description != "Review a change" || g.Source.LastFetch.At.IsZero() {
		t.Fatalf("get: %v %+v", err, g)
	}
	fs.remote["https://git.example.test/team/skills.git"] = cTeam2
	if c, err := svc.Fetch(ctx, "team"); err != nil || !c.OK || !strings.Contains(c.Text, "1 skill.") {
		t.Fatalf("fetch: %v %+v", err, c)
	}
	if g, _ := svc.Get(ctx, "team"); g.Head != cTeam2 || len(g.Skills) != 1 {
		t.Fatalf("after the second fetch: %+v", g)
	}
	if _, err := svc.Fetch(ctx, "local"); code(err) != 409 {
		t.Fatalf("a fetch of local: %v", err)
	}
	if _, txt, err := svc.Skill(ctx, "team", "review"); err != nil || !strings.Contains(txt, "review") {
		t.Fatalf("a skill's text: %q %v", txt, err)
	}
	if _, _, err := svc.Skill(ctx, "team", "beta"); code(err) != 404 {
		t.Fatalf("a skill the head no longer holds: %v", err)
	}
}

// A private source takes a tool credential shared by every project, picked by name and held to the picker's rule: the broker hands its token out for the fetch only; a failed
// fetch keeps the source and the head it had, in words; the credential cannot be removed while the source names it.
func TestSkillSourcesPrivateSourceAndItsCredential(t *testing.T) {
	s, svc, fs, tb, creds := newSources(t)
	s.PutProject("demo")
	bot := declared(t, creds, domain.NewCredential{Name: "forgejo-bot", Class: domain.ClassTool, ConnectorOnly: true, Fields: []string{"token"}})
	mine := declared(t, creds, domain.NewCredential{Name: "demo-token", Scope: domain.Scope{Project: "demo"}, Class: domain.ClassTool, Fields: []string{"value"}})
	file := declared(t, creds, domain.NewCredential{Name: "gh", Class: domain.ClassFile, Fields: []string{"value"}})
	choices, _ := svc.CredentialChoices(ctx)
	var names []string
	for _, c := range choices {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != bot.Name {
		t.Fatalf("the picker offers %v: a shared tool credential only (connector-only is fine: the fetch is the box's own, never a run's)", names)
	}
	url := "http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git"
	for _, c := range []domain.Credential{mine, file} {
		if _, err := svc.Add(ctx, 1, "acc", url, "main", c.Name); code(err) != 422 {
			t.Fatalf("a source with %s: %v", c.Name, err)
		}
	}
	a, err := svc.Add(ctx, 1, "acc", url, "main", bot.Name)
	if err != nil || !a.Fetch.OK || tb.asked[0] != "acc" || fs.mirrors[len(fs.mirrors)-1] != "acc@"+url+"#bot-token" {
		t.Fatalf("add with the bot's credential: %v %+v %v %v", err, a, tb.asked, fs.mirrors)
	}
	if h, _ := s.Read().History().Recent(ctx, 1); strings.Contains(h[0].Summary, "bot-token") || !strings.Contains(h[0].Summary, bot.Name) {
		t.Fatalf("history: %+v", h)
	}
	tb.value = "rotated-wrong"
	c, err := svc.Fetch(ctx, "acc")
	if err != nil || c.OK || c.Class != domain.ClassAuth || !strings.Contains(c.Detail, "authentication failed") || strings.Contains(c.Text+c.Detail, "rotated-wrong") {
		t.Fatalf("a refused fetch: %v %+v", err, c)
	}
	if g, _ := svc.Get(ctx, "acc"); g.Head != cTeam1 || g.Source.LastFetch.OK || len(g.Skills) != 2 {
		t.Fatalf("a failed fetch must keep the head it had: %+v", g)
	}
	if err := creds.Remove(ctx, 1, bot.Name); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "skill_source acc needs another credential") {
		t.Fatalf("removing a credential a source names: %v", err)
	}
	if _, err := svc.Add(ctx, 1, "ghost", "https://nowhere.example.test/x.git", "main", ""); err != nil {
		t.Fatalf("an unreachable source is kept, with words: %v", err)
	}
	if g, _ := svc.Get(ctx, "ghost"); g.Head != "" || g.Source.LastFetch.OK || !strings.Contains(g.Source.LastFetch.Detail, "could not be cloned") || strings.Contains(g.Source.LastFetch.Text, "cloned") || g.Words != "No skills are listed because the last fetch failed." {
		t.Fatalf("an unreachable source: %+v", g)
	}
}

// An address, a name or a branch the rule refuses never makes a row.
func TestSkillSourcesAddRefuses(t *testing.T) {
	s, svc, fs, _, _ := newSources(t)
	for _, tc := range []struct{ name, url, ref, want string }{
		{"Team", "https://x.test/r.git", "main", "cannot be used"},
		{"local", "https://x.test/r.git", "main", "already exists"},
		{"t", "file:///srv/x.git", "main", "https only"},
		{"t", "/srv/x.git", "main", "cannot be used"},
		{"t", "ssh://git@x.test/r.git", "main", "https only"},
		{"t", "http://git.example.test/r.git", "main", "Plain http"},
		{"t", "https://bot:tok@x.test/r.git", "main", "user name or password"},
		{"t", "https://x.test/r.git", "-x", "branch"},
		{"t", "https://x.test/r.git", "a..b", "branch"},
	} {
		if _, err := svc.Add(ctx, 1, tc.name, tc.url, tc.ref, ""); code(err) != 422 || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s %s: want a 422 with %q, got %v", tc.name, tc.url, tc.ref, tc.want, err)
		}
	}
	if l, _ := s.Read().SkillSources().List(ctx); len(l) != 1 || len(fs.mirrors) != 0 {
		t.Fatalf("a refused add left %+v, mirrored %v", l, fs.mirrors)
	}
	none := &integrations.SkillSources{UoW: s}
	if _, err := none.Add(ctx, 1, "t", "https://x.test/r.git", "main", ""); code(err) != 503 {
		t.Fatalf("no skills store: %v", err)
	}
	if l, _ := none.List(ctx); l[0].Words != integrations.NoSkillStore {
		t.Fatalf("no skills store: %+v", l)
	}
}

// A source whose skills an agent's current version or a project lists is removed with them released (removal_test.go); local never; the copy on disk goes.
func TestSkillSourcesRemove(t *testing.T) {
	s, svc, fs, _, _ := newSources(t)
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	s.PutSkillList(domain.UseAgent, "engineer", []string{"sw-dev", "team/review"})
	s.PutSkillList(domain.UseProject, "demo", []string{"team/beta"})
	g, _ := svc.Get(ctx, "team")
	if u := g.Skills[1].ListedBy; len(u) != 1 || u[0].Name != "engineer" || g.Skills[0].ListedBy[0].Kind != domain.UseProject {
		t.Fatalf("listed by: %+v", g.Skills)
	}
	if code(svc.Remove(ctx, 1, "local")) != 409 || code(svc.Remove(ctx, 1, "nosuch")) != 404 {
		t.Fatal("local, or a missing source, was not refused")
	}
	p, err := svc.Removal(ctx, "team")
	if err != nil || len(p.Holders) != 2 || !p.Holders[0].Releasable || !p.Holders[1].Releasable || p.Holders[0].Name != "engineer" {
		t.Fatalf("the plan: %+v %v", p, err)
	}
	s.PutSkillList(domain.UseAgent, "engineer", []string{"sw-dev"})
	s.PutSkillList(domain.UseProject, "demo", nil)
	if err := svc.Remove(ctx, 1, "team"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, "team"); code(err) != 404 || len(fs.dropped) != 1 {
		t.Fatalf("after the remove: %v, dropped %v", err, fs.dropped)
	}
	if h, _ := s.Read().History().Recent(ctx, 1); h[0].Action != "skillsource.removed" {
		t.Fatalf("history: %+v", h)
	}
}

// Resolve (the M4 hook) places each listed skill at its source's commit: a bare name is local's at main's head, <source>/<skill> a git source's at its last fetch; a skill a
// source lacks, an unknown source and a source never fetched are refused in words; a name listed twice is given once.
func TestSkillSourcesResolve(t *testing.T) {
	_, svc, _, _, _ := newSources(t)
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Resolve(ctx, []string{"sw-dev", "team/review", "local/sw-dev", "alpha"})
	if err != nil || len(got) != 3 {
		t.Fatalf("resolve: %v %+v", err, got)
	}
	want := []domain.ResolvedSkill{{Source: "local", Name: "sw-dev", Commit: cLocal, ExportDir: "/export/local/" + cLocal}, {Source: "team", Name: "review", Commit: cTeam1, ExportDir: "/export/team/" + cTeam1},
		{Source: "local", Name: "alpha", Commit: cLocal, ExportDir: "/export/local/" + cLocal}}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, tc := range []struct {
		names []string
		code  int
		words string
	}{
		{[]string{"team/sw-dev"}, 422, "not in skill source team"},
		{[]string{"vendor/x"}, 422, "does not exist"},
		{[]string{"../etc"}, 422, "not a skill name"},
	} {
		if _, err := svc.Resolve(ctx, tc.names); code(err) != tc.code || !strings.Contains(err.Error(), tc.words) {
			t.Errorf("%v: %v", tc.names, err)
		}
	}
	if _, err := svc.Add(ctx, 1, "ghost", "https://nowhere.example.test/x.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Resolve(ctx, []string{"ghost/x"}); code(err) != 409 || !strings.Contains(err.Error(), "the last fetch failed") {
		t.Fatalf("a source whose fetch failed, with no head: %v", err)
	}
}

// Missing is readiness's question asked of the same resolution as Resolve (the launcher's): a skill only a git source holds is ready, a local one is ready, and each one that
// cannot be given is said in words naming its source; a store that cannot be read is an error, never a missing skill.
func TestSkillSourcesMissing(t *testing.T) {
	_, svc, fs, _, _ := newSources(t)
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	if miss, err := svc.Missing(ctx, []string{"team/review", "sw-dev", "local/alpha"}); err != nil || len(miss) != 0 {
		t.Fatalf("a git source's skill and local ones: %v %v", miss, err)
	}
	if _, err := svc.Add(ctx, 1, "ghost", "https://nowhere.example.test/x.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	miss, err := svc.Missing(ctx, []string{"team/review", "team/greet", "ghost/x", "vendor/y", "nope"})
	if err != nil || len(miss) != 4 {
		t.Fatalf("missing: %v %v", miss, err)
	}
	for i, w := range []string{"team/greet is not in skill source team", "ghost/x cannot be given: source ghost: No skills are listed because the last fetch failed", "source vendor, which does not exist", "nope is not in skill source local"} {
		if !strings.Contains(miss[i], w) {
			t.Errorf("%d: %q, want %q", i, miss[i], w)
		}
	}
	if _, err := svc.Resolve(ctx, []string{"team/review", "team/greet"}); code(err) != 422 || !strings.Contains(err.Error(), "team/greet is not in skill source team") {
		t.Errorf("Resolve refuses with the same words: %v", err)
	}
	fs.commits = map[string]map[string]string{} // no export can be read
	if miss, err := svc.Missing(ctx, []string{"sw-dev"}); err == nil || miss != nil {
		t.Errorf("an export that cannot be read: %v %v", miss, err)
	}
}

// brokenGet is a unit of work whose skill source rows cannot be read (the database is down): only a missing source is a miss, any other error is the box's to retry.
type brokenRepos struct{ domain.Repos }

func (r brokenRepos) SkillSources() domain.SkillSourceRepo {
	return brokenSources{r.Repos.SkillSources()}
}

type brokenSources struct{ domain.SkillSourceRepo }

func (brokenSources) Get(context.Context, string) (domain.SkillSource, error) {
	return domain.SkillSource{}, errors.New("connection refused")
}

type brokenUoW struct{ domain.UnitOfWork }

func (u brokenUoW) Read() domain.Repos { return brokenRepos{u.UnitOfWork.Read()} }

func TestSkillSourcesAStoreErrorIsNotAMissingSource(t *testing.T) {
	s, svc, fs, _, _ := newSources(t)
	svc.UoW = brokenUoW{s}
	for _, names := range [][]string{{"team/review"}, {"sw-dev"}} {
		miss, err := svc.Missing(ctx, names)
		if err == nil || miss != nil || !strings.Contains(err.Error(), "connection refused") || code(err) == 422 {
			t.Errorf("%v: a source row that cannot be read is an error, not a miss: %v %v", names, miss, err)
		}
		if _, err := svc.Resolve(ctx, names); err == nil || code(err) == 422 {
			t.Errorf("%v: Resolve: %v", names, err)
		}
	}
	svc.UoW = s
	if miss, err := svc.Missing(ctx, []string{"vendor/y"}); err != nil || len(miss) != 1 || !strings.Contains(miss[0], "does not exist") {
		t.Errorf("a source that is not there is still a miss: %v %v", miss, err)
	}
	_ = fs
}

// Two skills that would be mounted under one name (local x and team/x) are a miss for Resolve and for Missing alike, in words that end in a full stop; an invalid name too.
func TestSkillSourcesAMountNameClashIsAMiss(t *testing.T) {
	_, svc, fs, _, _ := newSources(t)
	fs.commits[cLocal]["review"] = "local review"
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "main", ""); err != nil {
		t.Fatal(err)
	}
	miss, err := svc.Missing(ctx, []string{"review", "team/review", "../etc", "alpha"})
	if err != nil || len(miss) != 2 {
		t.Fatalf("missing: %v %v", miss, err)
	}
	if !strings.Contains(miss[0], "Two skills are named review (review and team/review)") || !strings.Contains(miss[1], "not a skill name") {
		t.Errorf("words: %q", miss)
	}
	for _, m := range miss {
		if !strings.HasSuffix(m, ".") {
			t.Errorf("a miss ends in a full stop: %q", m)
		}
	}
	got, err := svc.Resolve(ctx, []string{"review", "team/review"})
	if code(err) != 422 || !strings.Contains(err.Error(), "Two skills are named review") || len(got) != 1 {
		t.Errorf("Resolve refuses the same clash: %v %+v", err, got)
	}
	if got, err := svc.Resolve(ctx, []string{"review", "local/review", "team/beta"}); err != nil || len(got) != 2 {
		t.Errorf("the same skill by two spellings is not a clash: %v %+v", err, got)
	}
}

// A credential's Check on a skill source is a read-only probe: it asks the git address with the token, moves nothing (no mirror call, head and last fetch as they were) and keeps nothing.
func TestSkillSourceProbeMovesNothing(t *testing.T) {
	_, svc, fs, _, _ := newSources(t)
	if _, err := svc.Add(ctx, 1, "team", "https://git.example.test/team/skills.git", "", ""); err != nil {
		t.Fatal(err)
	}
	before, _ := svc.Get(ctx, "team")
	mirrors := len(fs.mirrors)
	fs.remote["https://git.example.test/team/skills.git"] = cTeam2 // the remote moved on
	c, err := svc.Probe(ctx, "team")
	if err != nil || !c.OK || !strings.Contains(c.Text, "Nothing was fetched") || len(fs.probes) != 1 || len(fs.mirrors) != mirrors {
		t.Fatalf("probe: %+v %v probes %v mirrors %v", c, err, fs.probes, fs.mirrors)
	}
	after, _ := svc.Get(ctx, "team")
	if after.Head != before.Head || !after.Source.LastFetch.At.Equal(before.Source.LastFetch.At) || after.Source.LastFetch.Text != before.Source.LastFetch.Text {
		t.Fatalf("a probe moved the source: %+v -> %+v", before, after)
	}
	delete(fs.remote, "https://git.example.test/team/skills.git")
	if c, err := svc.Probe(ctx, "team"); err != nil || c.OK || c.Class != domain.ClassUnreachable {
		t.Fatalf("an address that does not answer: %+v %v", c, err)
	}
	if _, err := svc.Probe(ctx, "local"); code(err) != 409 {
		t.Fatalf("the local source: %v", err)
	}
}
