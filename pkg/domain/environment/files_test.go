package environment

import (
	"strings"
	"testing"
)

// fn-envsecrets-fix 1, 10: a tool credential's file name starts with a letter or digit (the harness's /run/secrets/* glob skips a dotfile, so its value would not be masked), and every
// entry of the env's list is checked before the mode filters.
func TestEveryFileEntryIsCheckedThenTheModeFilters(t *testing.T) {
	for _, n := range []string{".netrc", ".", "..", "-x", "_x", "a/b", "", strings.Repeat("a", 65)} {
		if SecretFileName(n) {
			t.Errorf("%q is accepted as a tool credential's file name", n)
		}
	}
	for _, n := range []string{"admin-password", "key.pem", "A_1", strings.Repeat("a", 64)} {
		if !SecretFileName(n) {
			t.Errorf("%q is refused (control)", n)
		}
	}
	user, pass := FileUse{Secret: 1, File: "user", InRO: true}, FileUse{Secret: 2, File: "pass"}
	plan := func(mode string, files ...FileUse) RunPlan {
		return Compose(Inputs{Mode: mode, Env: Environment{Files: files}})
	}
	for _, c := range []struct {
		mode  string
		files []FileUse
		want  []string // the files given; nil with bad set: refused
		bad   string   // a word the refusal names
	}{
		{mode: "ro", files: []FileUse{user, pass}, want: []string{"user"}},
		{mode: "brainstorm", files: []FileUse{user, pass}, want: []string{"user"}},
		{mode: "rw", files: []FileUse{user, pass}, want: []string{"user", "pass"}},
		{mode: "ro", files: []FileUse{user, {Secret: 2, File: ".pass"}}, bad: ".pass"}, // a bad rw-only entry fails an ro run too
		{mode: "rw", files: []FileUse{{Secret: 1, File: "f", InRO: true}, {Secret: 2, File: "f", InRO: true}}, bad: `"f"`},
		{mode: "rw"},
	} {
		p := plan(c.mode, c.files...)
		var got []string
		for _, f := range p.Files {
			got = append(got, f.File)
		}
		if c.bad != "" {
			if f := p.Problem(ProblemFiles); f == nil || !strings.Contains(f.Text, c.bad) || len(p.Files) != 0 {
				t.Errorf("%s %v: want a refusal naming %s and no file, got %+v", c.mode, c.files, c.bad, p)
			}
			continue
		}
		if p.Problem(ProblemFiles) != nil || strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s %v: got %v %+v, want %v", c.mode, c.files, got, p.Problems, c.want)
		}
	}
	p := Compose(Inputs{Mode: "rw", Env: Environment{FilesUnreadable: "not a list"}})
	if f := p.Problem(ProblemFiles); f == nil || !strings.Contains(f.Text, "cannot be read") {
		t.Errorf("an unreadable list must be a problem, never an empty list: %+v", p)
	}
}
