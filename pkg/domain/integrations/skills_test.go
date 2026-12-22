package integrations

import "testing"

func TestParseSkillName(t *testing.T) {
	for in, want := range map[string][2]string{"sw-dev": {"local", "sw-dev"}, "local/sw-dev": {"local", "sw-dev"}, "team/review": {"team", "review"}, "a-b/x.y_z": {"a-b", "x.y_z"}} {
		s, k, err := ParseSkillName(in)
		if err != nil || s != want[0] || k != want[1] {
			t.Errorf("%s: %s %s %v", in, s, k, err)
		}
	}
	for _, bad := range []string{"", "/x", "team/", "Team/x", "team/../x", "a/b/c", "../etc", "team/-x"} {
		if _, _, err := ParseSkillName(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if QualifiedSkill("local", "x") != "x" || QualifiedSkill("team", "x") != "team/x" {
		t.Error("QualifiedSkill")
	}
}

func TestSkillSourceRules(t *testing.T) {
	ok := []string{"https://git.example.test/team/skills.git", "https://github.com/acme/skills", "http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git", "http://localhost:3030/x.git", "http://[::1]:3030/x.git"}
	for _, u := range ok {
		if err := ValidateSkillSourceURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"", " https://x.test/r.git", "/srv/skills.git", "file:///srv/skills.git", "ssh://git@x.test/r.git", "git@x.test:r.git", "ext::sh -c id", "http://10.0.0.5/r.git",
		"http://git.example.test/r.git", "https://user:pw@x.test/r.git", "https://x.test/r.git?a=1", "https:///r.git"} {
		if err := ValidateSkillSourceURL(u); err == nil {
			t.Errorf("%q was taken", u)
		}
	}
	for r, want := range map[string]bool{"main": true, "release/skills": true, "v1.2": true, "-x": false, "a..b": false, "a/": false, "x.lock": false, "": false, "a b": false, "a//b": false} {
		if ValidGitRef(r) != want {
			t.Errorf("ref %q: want %v", r, want)
		}
	}
	if (SkillSource{Name: "local", Kind: SkillSourceLocal, URL: "https://x.test/r.git", Ref: "main"}).Validate() == nil {
		t.Error("a second local source was taken")
	}
	if err := (SkillSource{Name: "team", Kind: SkillSourceGit, URL: "https://x.test/r.git", Ref: "main"}).Validate(); err != nil {
		t.Error(err)
	}
}

// A skill source's fetch is the box's own git call, never a run's: a connector-only tool credential may be its token (the code host's bot token), a project's may not.
func TestSkillSourceCredentialRule(t *testing.T) {
	bot := Credential{Name: "codehosts/forgejo/token", Class: ClassTool, ConnectorOnly: true, Vault: VaultRef{Mount: "agent_orchestrator", Path: "codehosts/forgejo", Field: "token"}}
	mine := Credential{Name: "projects/demo/t/value", Class: ClassTool, Vault: VaultRef{Mount: "projects", Path: "demo/t", Field: "value"}}
	if err := Offered(bot, For{Use: UseSkillSource}); err != nil {
		t.Errorf("the bot token: %v", err)
	}
	if Offered(mine, For{Use: UseSkillSource}) == nil {
		t.Error("a project's credential was offered to a skill source (of no project)")
	}
	if Offered(bot, For{Use: UseEnvFile}) == nil || Offered(bot, For{Use: UseToolServer}) == nil {
		t.Error("a connector-only credential was offered to a run's use")
	}
}
