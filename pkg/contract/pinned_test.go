package contract

import "testing"

func TestPinnedImageJoinsOnceAndRefusesAMismatch(t *testing.T) {
	const a = "sha256:" + "aa"
	const b = "sha256:" + "bb"
	for _, c := range []struct {
		ref, digest, want string
		fails             bool
	}{
		{"localhost/ao-env", a, "localhost/ao-env@" + a, false},
		{"docker.io/library/alpine@" + a, a, "docker.io/library/alpine@" + a, false},  // the ref names the same digest: one digest, never ref@d@d
		{"docker.io/library/alpine@" + a, b, "", true},                                // another digest: refused, the ref's digest never wins over the column
		{"docker.io/library/alpine@" + a, "", "docker.io/library/alpine@" + a, false}, // no digest given: the ref's own is the one
		{"localhost/ao-env", "", "", true},                                            // no digest at all
		{"x@", a, "", true},
	} {
		got, err := PinnedImage(c.ref, c.digest)
		if (err != nil) != c.fails || got != c.want {
			t.Errorf("PinnedImage(%q, %q) = %q, %v; want %q (fails %v)", c.ref, c.digest, got, err, c.want, c.fails)
		}
	}
}

func TestSplitImageKeepsTheDigestColumnAuthoritative(t *testing.T) {
	const a, b = "sha256:aa", "sha256:bb"
	for _, c := range []struct {
		ref, digest, bare, dig string
		fails                  bool
	}{
		{"localhost/x", a, "localhost/x", a, false},
		{"localhost/x", "", "localhost/x", "", false},
		{"localhost/x@" + a, a, "localhost/x", a, false},
		{"localhost/x@" + a, "", "localhost/x", a, false},
		{"localhost/x@" + a, b, "", "", true},
	} {
		bare, dig, err := SplitImage(c.ref, c.digest)
		if (err != nil) != c.fails || bare != c.bare || dig != c.dig {
			t.Errorf("SplitImage(%q, %q) = %q, %q, %v", c.ref, c.digest, bare, dig, err)
		}
	}
}
