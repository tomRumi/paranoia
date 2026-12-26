package tools

import (
	"testing"

	"agent_orchestrator/pkg/redact"
)

func TestRedactPatternsMasksAShortenedToken(t *testing.T) {
	const piece = "ghp_Ab3dEf6h" // put together at run time, so the source holds no whole shape
	for _, before := range []string{"", "x ", "MY_", "q=%3D", "p%2F", `a\n`, `a\t`, `&`, "user:"} {
		for _, after := range []string{"", "...", " -- result failed"} {
			if got, want := string(RedactPatterns([]byte(before+piece+after))), before+redact.Mask+after; got != want {
				t.Errorf("%q: got %q, want %q", before+piece+after, got, want)
			}
		}
	}
	for _, in := range []string{"Bash task-force", "it is risk-free", "a disk-usage...", "ghp_Ab3dEf6h and more", "result failed", "a sk- prefix..."} {
		if got := string(RedactPatterns([]byte(in))); got != in {
			t.Errorf("%q was changed to %q", in, got)
		}
	}
}
