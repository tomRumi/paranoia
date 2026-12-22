package environment

import (
	"strings"
	"testing"
)

// ImageFindings is what the image's check says about a plan: an image with no digest, one never checked, one that lacks a need, one never asked about a need; a checked image that has
// them all says nothing. Each is a sentence in the owner's words.
func TestImageFindings(t *testing.T) {
	needs := []string{"bash", "jq", "git"}
	for _, c := range []struct {
		name  string
		image string
		check *ImageCheck
		want  string // "" none; else a text it holds
	}{
		{"none pinned", "", nil, "no image is pinned"},
		{"no digest", "localhost/x", nil, "no image is pinned"},
		{"never checked", "localhost/x@sha256:aa", nil, "has not been checked"},
		{"lacks", "localhost/x@sha256:aa", &ImageCheck{Probed: needs, Missing: []string{"jq", "git"}}, "lacks jq, git"},
		{"a need never asked", "localhost/x@sha256:aa", &ImageCheck{Probed: []string{"bash", "jq"}}, "has not been checked for git"},
		{"all there", "localhost/x@sha256:aa", &ImageCheck{Probed: needs}, ""},
	} {
		got := ImageFindings(c.image, c.check, needs)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s: %+v", c.name, got)
		case c.want != "" && (len(got) != 1 || got[0].Code != ProblemImage || !strings.Contains(got[0].Text, c.want)):
			t.Errorf("%s: %+v, want %q", c.name, got, c.want)
		}
		for _, f := range got {
			if strings.Contains(f.Text, "sha256") || strings.Contains(f.Text, "digest") {
				t.Errorf("%s: the words show the digest: %q", c.name, f.Text)
			}
		}
	}
}

func TestImageDigestOf(t *testing.T) {
	if d := ImageDigestOf("localhost/x@sha256:aa"); d != "sha256:aa" {
		t.Errorf("%q", d)
	}
	if d := ImageDigestOf("localhost/x"); d != "" {
		t.Errorf("%q", d)
	}
}
