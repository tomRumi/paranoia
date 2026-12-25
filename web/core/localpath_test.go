package core

import (
	"strings"
	"testing"
)

func TestLocalPathKeepsOnlyPathsOfThisSite(t *testing.T) {
	for _, n := range []string{"/", "/inbox", "/integrations/tools/a%20b?x=%2F%2Fy#z", "/skills/a b", "/card/PAR-1?back=https://example.com", "/" + strings.Repeat("a", 1999)} {
		if LocalPath(n) != n {
			t.Errorf("%q is refused", n)
		}
	}
	for _, n := range []string{"", "inbox", "https://evil.example/", "//evil.example", `/\evil.example`, `\/evil.example`, "/\t/evil.example", "/\n/evil.example", "/\r/evil.example",
		"/\x00/evil.example", "/\x7f/evil.example", "/\u0085/evil.example", "/inbox?a=\tb", "/%2F/evil.example", "/%2fevil.example", "%2F%2Fevil.example", "/%5Cevil.example",
		"/%09/evil.example", "/%252F/evil.example", "/%25252F/evil.example", "/%zz", " /inbox",
		"/" + strings.Repeat("a", 2000), "/%" + strings.Repeat("25", 500000)} {
		if got := LocalPath(n); got != "" {
			t.Errorf("%q is taken as %q", n, got)
		}
	}
}
