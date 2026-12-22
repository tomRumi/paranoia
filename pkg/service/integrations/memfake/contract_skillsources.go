package memfake

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/integrations"
)

func addSource(t *testing.T, b Backend, s integrations.SkillSource) integrations.SkillSource {
	t.Helper()
	var got integrations.SkillSource
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		var err error
		got, err = r.SkillSources().Add(ctx, b.Actor, s)
		return err
	}); err != nil {
		t.Fatalf("add %s: %v", s.Name, err)
	}
	return got
}

func toolCredential(t *testing.T, b Backend, name string) integrations.Credential {
	t.Helper()
	var c integrations.Credential
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		rows, err := r.Credentials().Declare(ctx, b.Actor, integrations.NewCredential{Name: name, Class: integrations.ClassTool, Fields: []string{"value"}, GlobalMount: "agent_orchestrator"}.Rows())
		if err == nil {
			c = rows[0]
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return c
}

// The local source is there from the migration; a git source is added with its credential and read back by name and in the list (local first, then by name); a second
// one of the same name, a credential that does not exist, and a write through Read are refused; a missing one is a 404.
func skillSourcesLocalAndAdd(t *testing.T, b Backend) {
	l, err := b.UoW.Read().SkillSources().List(bg)
	if err != nil || len(l) != 1 || l[0].Name != "local" || l[0].Kind != integrations.SkillSourceLocal || l[0].Ref != "main" || l[0].URL != "" || l[0].Head != "" || l[0].Credential != nil || l[0].ID == 0 {
		t.Fatalf("the local source: %v %+v", err, l)
	}
	cred := toolCredential(t, b, "team-skills-token")
	team := addSource(t, b, integrations.SkillSource{Name: "team", Kind: integrations.SkillSourceGit, URL: "https://git.example.test/team/skills.git", Ref: "main", Credential: &cred})
	addSource(t, b, integrations.SkillSource{Name: "alpha", Kind: integrations.SkillSourceGit, URL: "http://127.0.0.1:3030/bot/a.git", Ref: "release/1"})
	if team.ID == 0 || team.Kind != integrations.SkillSourceGit || team.Credential == nil || team.Credential.ID != cred.ID {
		t.Fatalf("Add returned %+v", team)
	}
	got, err := b.UoW.Read().SkillSources().Get(bg, "team")
	if err != nil || got.ID != team.ID || got.URL != "https://git.example.test/team/skills.git" || got.Ref != "main" || got.Head != "" || !got.LastFetch.At.IsZero() ||
		got.Credential == nil || got.Credential.Name != "credentials/team-skills-token/value" || got.Credential.Class != integrations.ClassTool || !got.Credential.Scope.Global() {
		t.Fatalf("read back %v %+v", err, got)
	}
	if a, _ := b.UoW.Read().SkillSources().Get(bg, "alpha"); a.Credential != nil || a.Ref != "release/1" {
		t.Fatalf("a source with no credential reads back %+v", a)
	}
	l, _ = b.UoW.Read().SkillSources().List(bg)
	var names []string
	for _, s := range l {
		names = append(names, s.Name)
	}
	if !reflect.DeepEqual(names, []string{"local", "alpha", "team"}) {
		t.Fatalf("List order: %v", names)
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.SkillSources().Add(ctx, b.Actor, integrations.SkillSource{Name: "team", Kind: integrations.SkillSourceGit, URL: "https://x.test/r.git", Ref: "main"})
		return err
	})
	refusedWith(t, "a second source of the same name", err, 422)
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.SkillSources().Add(ctx, b.Actor, integrations.SkillSource{Name: "ghost", Kind: integrations.SkillSourceGit, URL: "https://x.test/r.git", Ref: "main", Credential: &integrations.Credential{ID: cred.ID + 100000}})
		return err
	})
	refusedWith(t, "a credential that does not exist", err, 422)
	_, err = b.UoW.Read().SkillSources().Get(bg, "nosuch")
	refusedWith(t, "a missing source", err, 404)
	if _, err := b.UoW.Read().SkillSources().Add(bg, b.Actor, integrations.SkillSource{Name: "outside", Kind: integrations.SkillSourceGit, URL: "https://x.test/r.git", Ref: "main"}); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("an add through Read: want ErrReadOnly, got %v", err)
	}
}

// A fetch keeps its head and words; a failed one keeps the head it had. The credential's UsedBy names the source and its rows cannot go while it does; the local source cannot
// be removed; a git source can, and then its credential can.
func skillSourcesFetchAndRemove(t *testing.T, b Backend) {
	cred := toolCredential(t, b, "vendor-token")
	v := addSource(t, b, integrations.SkillSource{Name: "vendor", Kind: integrations.SkillSourceGit, URL: "https://git.example.test/v/skills.git", Ref: "main", Credential: &cred})
	head := "0123456789abcdef0123456789abcdef01234567"
	at := time.Now().UTC().Truncate(time.Second)
	fetch := func(h string, c integrations.Check) error {
		return b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
			return r.SkillSources().RecordFetch(ctx, v.ID, h, c)
		})
	}
	if err := fetch(head, integrations.Check{At: at, OK: true, Text: "fetched: 2 skills"}); err != nil {
		t.Fatal(err)
	}
	if err := fetch("", integrations.Check{At: at.Add(time.Minute), OK: false, Text: "the repository did not answer"}); err != nil {
		t.Fatal(err)
	}
	got, _ := b.UoW.Read().SkillSources().Get(bg, "vendor")
	if got.Head != head || got.LastFetch.OK || got.LastFetch.Text != "the repository did not answer" || !got.LastFetch.At.Equal(at.Add(time.Minute)) {
		t.Fatalf("after a failed fetch: %+v", got)
	}
	refusedWith(t, "a fetch of a source that does not exist", b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.SkillSources().RecordFetch(ctx, v.ID+1000, head, integrations.Check{At: at, OK: true})
	}), 404)
	uses, err := b.UoW.Read().Credentials().UsedBy(bg, []integrations.Credential{cred})
	if err != nil || len(uses[cred.ID]) != 1 || uses[cred.ID][0].Kind != integrations.UseSkillSource || uses[cred.ID][0].Name != "vendor" || uses[cred.ID][0].Href != "/integrations/skills/vendor" {
		t.Fatalf("the credential's UsedBy: %v %+v", err, uses)
	}
	rmCred := func() error {
		return b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
			_, err := r.Credentials().RemoveEntry(ctx, cred.Vault.FullPath())
			return err
		})
	}
	local, _ := b.UoW.Read().SkillSources().Get(bg, "local")
	rm := func(id int64) error {
		return b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.SkillSources().Remove(ctx, id) })
	}
	refusedWith(t, "removing the local source", rm(local.ID), 409)
	refusedWith(t, "removing a source that does not exist", rm(v.ID+1000), 404)
	if err := rm(v.ID); err != nil {
		t.Fatal(err)
	}
	_, err = b.UoW.Read().SkillSources().Get(bg, "vendor")
	refusedWith(t, "a removed source", err, 404)
	if err := rmCred(); err != nil {
		t.Fatalf("the credential of a removed source: %v", err)
	}
}

// Listers reads the skill lists of the agents' current versions and of the projects: a bare name is a skill of local (so is local/<skill>), <source>/<skill> is that source's.
func skillSourcesListers(t *testing.T, b Backend) {
	b.PutSkillList(t, integrations.UseAgent, "engineer", []string{"sw-dev", "team/review", "local/engine-hardening"})
	b.PutSkillList(t, integrations.UseProject, "demo", []string{"team/review", "sw-dev"})
	b.PutSkillList(t, integrations.UseProject, "quiet", nil)
	l, err := b.UoW.Read().SkillSources().Listers(bg, "local")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"sw-dev": {"agent engineer", "project demo"}, "engine-hardening": {"agent engineer"}}
	if got := listerWords(l); !reflect.DeepEqual(got, want) {
		t.Fatalf("local: %v, want %v", got, want)
	}
	l, _ = b.UoW.Read().SkillSources().Listers(bg, "team")
	if got := listerWords(l); !reflect.DeepEqual(got, map[string][]string{"review": {"agent engineer", "project demo"}}) {
		t.Fatalf("team: %v", got)
	}
	if l["review"][0].Href != "/agents/engineer/config" || l["review"][1].Href != "/projects/demo/settings" || l["review"][1].Project != "demo" {
		t.Fatalf("the links: %+v", l["review"])
	}
	if l, _ := b.UoW.Read().SkillSources().Listers(bg, "nobody"); len(l) != 0 {
		t.Fatalf("a source no list names: %v", l)
	}
}

func listerWords(l map[string][]integrations.Use) map[string][]string {
	out := map[string][]string{}
	for k, us := range l {
		for _, u := range us {
			out[k] = append(out[k], string(u.Kind)+" "+u.Name)
		}
	}
	return out
}
