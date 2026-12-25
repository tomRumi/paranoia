package environment

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/environment"
)

func TestTheBuildCacheOfTheFormAndItsLine(t *testing.T) {
	in := inputOf(url.Values{"cache_folders": {"/state/a\r\n/state/b"}, "cache_command": {" make \n"}})
	if in.CacheFolders != "/state/a\r\n/state/b" || in.CacheCommand != "make" {
		t.Fatalf("%q %q", in.CacheFolders, in.CacheCommand)
	}
	got := strings.Join(cacheLines(environment.CacheState{Commit: "0123456789abcdef", BuiltAt: time.Now().Add(-3 * time.Hour), Bytes: 465_000_000, LayersBytes: 1_650_000_000, Failed: "boom"}), " | ")
	want := "Base of commit 0123456789, made 3 h ago, 465 MB. The agents' own layers together: 1.6 GB. | The last fill failed: boom"
	if got != want {
		t.Fatal(got)
	}
}
