package store

import "testing"

// The image of an env version change is stored as the reference without a digest and the digest apart; a reference of one digest with a column of another is refused.
func TestAnEnvChangeStoresNoDigestInTheRef(t *testing.T) {
	a, b := "sha256:aa", "sha256:bb"
	img := "docker.io/library/alpine@" + a
	ch := EnvChange{Image: &img, Digest: &a}
	if err := splitChangedImage(&ch); err != nil || *ch.Image != "docker.io/library/alpine" || *ch.Digest != a {
		t.Fatalf("split: %v %v %v", err, *ch.Image, *ch.Digest)
	}
	ch = EnvChange{Image: &img}
	if err := splitChangedImage(&ch); err != nil || *ch.Digest != a {
		t.Fatalf("a ref with its own digest and none given: %v", err)
	}
	ch = EnvChange{Image: &img, Digest: &b}
	if err := splitChangedImage(&ch); err == nil {
		t.Fatal("a ref of one digest and a column of another must be refused")
	}
}
