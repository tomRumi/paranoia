package environment

import (
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
)

// The change line names the image as one reference: a ref that already names its digest is not given a second one.
func TestTheChangeLineNamesTheImageOnce(t *testing.T) {
	d := "sha256:" + strings.Repeat("cd", 32)
	for _, ref := range []string{"localhost/tools", "docker.io/library/alpine@" + d} {
		got := changes(environment.Current{}, environment.Change{Pin: &environment.Pin{Ref: ref, Digest: d}})
		if len(got) == 0 || strings.Count(got[0], "@") != 1 || !strings.HasPrefix(got[0], "image ") {
			t.Errorf("ref %q: %v", ref, got)
		}
	}
}

// A pin whose reference names another digest than the one recorded is refused in words, with nothing saved.
func TestAPinOfARefWithAnotherDigestIsRefused(t *testing.T) {
	d, o := "sha256:"+strings.Repeat("cd", 32), "sha256:"+strings.Repeat("ef", 32)
	s := &Service{Pin: func(_ context.Context, ref string) (environment.Pin, error) {
		return environment.Pin{Ref: "docker.io/library/alpine@" + o, Digest: d}, nil
	}}
	if _, err := s.pin(context.Background(), "alpine"); err == nil || !strings.Contains(err.Error(), "must be the same image") {
		t.Fatalf("pin: %v", err)
	}
}
