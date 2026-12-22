// Package webtest is what the app's tests share to write to it as a browser does: a write carries the Origin of the site it goes to (web/core originCheck refuses one that does not).
package webtest

import (
	"net/http"
	"net/url"
	"strings"
)

// PostForm posts a form as a browser on the same site would: Content-Type form, and the Origin of the URL it goes to.
func PostForm(c *http.Client, target string, v url.Values) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(v.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if u, err := url.Parse(target); err == nil {
		req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	}
	return c.Do(req)
}
