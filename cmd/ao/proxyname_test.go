package main

import (
	"os"
	"testing"
)

// One name for the egress proxy: the launcher, the log's collector and the status page read the same resolved value. AO_SQUID unset is the default proxy (ao-squid), never "not
// configured": there is no launcher without walls, and walls always have their proxy. (The collector once read the raw env while the launcher defaulted it: an instance with
// AO_SQUID unset ran its runs behind ao-squid and said "Proxy not configured".)
func TestTheProxyHasOneName(t *testing.T) {
	for env, want := range map[string]string{"": "ao-squid", "sq-2": "sq-2"} {
		if env == "" {
			os.Unsetenv("AO_SQUID")
		} else {
			t.Setenv("AO_SQUID", env)
		}
		w := newWalls(nil, t.TempDir(), "ao")
		name, col := proxyLogOf(nil, w)
		if w.Net.Squid != want || name != want || col == nil || col.Squid != want {
			t.Errorf("AO_SQUID=%q: launcher %q, status page %q, collector %+v; want %q for all three", env, w.Net.Squid, name, col, want)
		}
	}
}
