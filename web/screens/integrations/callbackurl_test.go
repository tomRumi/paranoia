package integrations

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The callback address the page shows follows how the browser came (core.OverHTTPS), not a header any peer can send: https unless the host is this machine and the browser came in plain.
func TestTheCallbackAddressFollowsHowTheBrowserCame(t *testing.T) {
	for _, c := range []struct {
		host, remote, proto, want string
	}{
		{"box.example.org", "127.0.0.1:5000", "https", "https://box.example.org/integrations/oauth/callback"}, // behind tailscale serve
		{"box.example.org", "192.0.2.7:5000", "http", "https://box.example.org/integrations/oauth/callback"},  // a header from another peer is not believed
		{"127.0.0.1:8310", "127.0.0.1:5000", "", "http://127.0.0.1:8310/integrations/oauth/callback"},         // an ssh tunnel to localhost
		{"localhost:8310", "127.0.0.1:5000", "", "http://localhost:8310/integrations/oauth/callback"},
		{"localhost:8310", "192.0.2.7:5000", "http", "http://localhost:8310/integrations/oauth/callback"}, // this machine's own name, whoever asks
		{"box.example.org", "192.0.2.7:5000", "", "https://box.example.org/integrations/oauth/callback"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host, r.RemoteAddr = c.host, c.remote
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if got := callbackURL(r); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
