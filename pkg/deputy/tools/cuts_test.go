package tools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClipNeverSplitsACharacter(t *testing.T) {
	long := "a" + strings.Repeat("é", 700)
	if got := clip(long, 300); !utf8.ValidString(got) || !strings.HasSuffix(got, "é...") {
		t.Errorf("%q", got)
	}
}
