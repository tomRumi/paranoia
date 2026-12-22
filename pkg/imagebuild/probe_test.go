package imagebuild

import (
	"context"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// Lacks: a need the image was asked about and did not have is missing; one it was never asked about (or an image never checked, nil) is unchecked, never missing.
func TestLacksNeverJudgesWhatWasNotAsked(t *testing.T) {
	var none *Checked
	if m, u := none.Lacks([]string{"bash"}); len(m) != 0 || !slices.Equal(u, []string{"bash"}) {
		t.Fatalf("never checked: missing %v unchecked %v", m, u)
	}
	c := &Checked{Probed: []string{"bash", "jq"}, Missing: []string{"jq"}}
	if m, u := c.Lacks([]string{"bash", "jq", "git"}); !slices.Equal(m, []string{"jq"}) || !slices.Equal(u, []string{"git"}) {
		t.Fatalf("missing %v unchecked %v", m, u)
	}
}

// --- with a database (CI box) ---

// The check is read from the image itself (no label): it starts the image once under the run walls, offline, asks its shell for each need, and records per digest what it
// found. An image whose shell lacks bash and jq is recorded so; the same image checked again with them (a debian with bash and jq, built by hand) replaces that answer.
func TestTheCheckReadsTheImageNotALabel(t *testing.T) {
	f := newFixture(t)
	f.runtimeImages()
	ctx := context.Background()
	c := f.r.checker()
	digest := "sha256:" + strings.Repeat("ab", 32)
	f.lacks = []string{"bash", "jq"}
	got, err := c.Check(ctx, "localhost/byhand", digest)
	if err != nil || !slices.Equal(got.Missing, []string{"bash", "jq"}) {
		t.Fatalf("alpine-like: %+v %v", got, err)
	}
	run := f.podman[len(f.podman)-1]
	for _, want := range []string{"--network none", "--entrypoint /bin/sh", "--cap-drop ALL", "localhost/byhand@" + digest, "ao-probe bash jq"} {
		if !strings.Contains(run, want) {
			t.Errorf("the check's start lacks %q: %s", want, run)
		}
	}
	if st, _ := State(ctx, f.pool, "localhost/byhand", digest); !slices.Equal(st.Missing, []string{"bash", "jq"}) || st.Checked == nil {
		t.Fatalf("state: %+v", st)
	}
	f.lacks = nil
	if _, err := c.Check(ctx, "localhost/byhand", digest); err != nil {
		t.Fatal(err)
	}
	if st, _ := State(ctx, f.pool, "localhost/byhand", digest); len(st.Missing) != 0 || len(st.Unchecked) != 0 {
		t.Fatalf("debian with bash and jq: %+v", st)
	}
	if st, _ := State(ctx, f.pool, "localhost/never", "sha256:"+strings.Repeat("cd", 32)); st.Checked != nil || !slices.Equal(st.Unchecked, []string{"bash", "jq"}) {
		t.Fatalf("an image never checked: %+v", st)
	}
	if _, err := c.Check(ctx, "localhost/nostart", digest); err == nil || !strings.Contains(err.Error(), "does not start") {
		t.Fatalf("an image with no shell: %v", err)
	}
}

// A ref that already names its digest (the template's seed ref once did) is checked as that one ref: ref@d@d is refused by podman (exit 125) and the check never ran.
func TestTheCheckNeverDoublesADigest(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	img, err := contract.PinnedImage("docker.io/library/alpine@"+d, d)
	if err != nil || strings.Count(img, "@") != 1 || img != "docker.io/library/alpine@"+d {
		t.Fatalf("the probe would be asked for %q", img)
	}
}

// A ref that names one digest while the record holds another is not checked as either: the check says so in words and never starts a container.
func TestTheCheckRefusesARefOfAnotherDigest(t *testing.T) {
	d := "sha256:" + strings.Repeat("ab", 32)
	other := "sha256:" + strings.Repeat("cd", 32)
	c := &Checker{}
	if _, err := c.Check(context.Background(), "docker.io/library/alpine@"+other, d); err == nil || !strings.Contains(err.Error(), "must be the same image") {
		t.Fatalf("a ref and a digest of two images: %v", err)
	}
}
