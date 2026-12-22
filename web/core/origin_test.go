package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every write must say it comes from this site: an Origin that is this host, or Sec-Fetch-Site same-origin. A write with neither (a script, a stray form from elsewhere) is refused in
// plain words, for every method that changes things; reads pass as they are.
func TestAWriteWithNoOriginIsRefusedAndOneFromThisSitePasses(t *testing.T) {
	var reached int
	h := (&Server{}).originCheck(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	for _, c := range []struct {
		name, method string
		hdr          map[string]string
		want         int
	}{
		{"a POST with neither header", "POST", nil, 403},
		{"a PUT with neither header", "PUT", nil, 403},
		{"a PATCH with neither header", "PATCH", nil, 403},
		{"a DELETE with neither header", "DELETE", nil, 403},
		{"a POST from another origin", "POST", map[string]string{"Origin": "http://evil.example"}, 403},
		{"a POST from another site by fetch metadata", "POST", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"a POST of a user-started navigation (none)", "POST", map[string]string{"Sec-Fetch-Site": "none"}, 403},
		{"a POST with an Origin that is this host", "POST", map[string]string{"Origin": "http://app.test"}, 200},
		{"a POST with Sec-Fetch-Site same-origin", "POST", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200},
		{"a DELETE with an Origin that is this host", "DELETE", map[string]string{"Origin": "http://app.test"}, 200},
		{"a GET with neither header", "GET", nil, 200},
	} {
		reached = 0
		q := httptest.NewRequest(c.method, "http://app.test/cards", strings.NewReader("x=1"))
		for k, v := range c.hdr {
			q.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		if w.Code != c.want || (c.want == 200) != (reached == 1) {
			t.Errorf("%s: %d (handler reached %d times), want %d", c.name, w.Code, reached, c.want)
		}
		if c.want == 403 && !strings.Contains(w.Body.String(), "not done") {
			t.Errorf("%s: the refusal is not in words: %q", c.name, w.Body.String())
		}
	}
}
