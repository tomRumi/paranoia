// Package sitehealth answers one question for every "ok" the product says about a website: does the site WORK for a visitor? The front page, the pages a card touched, and every
// stylesheet, script, image and icon they link (same host) must answer 200. A content hash or an exit code cannot say this: a restore once left every static file of a site unreadable to the
// web server (403) and every fingerprint still matched. The product does not trust a connector's own "ok" for this; pkg/connector asks the connector's `health` verb around every verb that writes (guard.go). `ao sitehealth` is the same look from outside (ops/outside-observed.sh).
package sitehealth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// NoStyle is the key under which a page that links no stylesheet is reported (status 0): an unstyled page is not a working one.
const NoStyle = "<no stylesheet linked from the front page>"

const maxRefs = 300 // per page; more is not read

// Report is the status of every URL looked at (0: no answer). Keys are absolute URLs, plus NoStyle when the front page links no stylesheet.
type Report map[string]int

var (
	tagRe    = regexp.MustCompile(`(?is)<(link|script|img|source|video|audio)\b[^>]*>`)
	attrRe   = regexp.MustCompile(`(?is)([a-z][a-z0-9:-]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	preloads = map[string]bool{"style": true, "script": true, "image": true, "font": true}
)

// refs returns the same-host URLs a page links, once each in order, and the number of stylesheets among them.
func refs(page *url.URL, body string) (out []string, styles int) {
	seen := map[string]bool{}
	add := func(r string) {
		u, err := page.Parse(strings.TrimSpace(r))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() != page.Hostname() {
			return
		}
		u.Fragment = ""
		if s := u.String(); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, m := range tagRe.FindAllStringSubmatch(body, -1) {
		tag, a := strings.ToLower(m[1]), map[string]string{}
		for _, x := range attrRe.FindAllStringSubmatch(m[0], -1) {
			v := x[2] + x[3] + x[4]
			a[strings.ToLower(x[1])] = v
		}
		rel := strings.ToLower(a["rel"])
		switch {
		case tag == "link" && a["href"] != "" && (strings.Contains(rel, "stylesheet") || strings.Contains(rel, "icon") || (rel == "preload" && preloads[a["as"]])):
			add(a["href"])
			if strings.Contains(rel, "stylesheet") {
				styles++
			}
		case tag == "script" && a["src"] != "":
			add(a["src"])
		case (tag == "img" || tag == "source" || tag == "video" || tag == "audio") && a["src"] != "":
			add(a["src"])
		}
		if (tag == "img" || tag == "source") && a["srcset"] != "" {
			for _, c := range strings.Split(a["srcset"], ",") {
				if f := strings.Fields(c); len(f) > 0 {
					add(f[0])
				}
			}
		}
	}
	return out, styles
}

func get(ctx context.Context, c *http.Client, u string, body bool) (int, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, ""
	}
	req.Header.Set("User-Agent", "ao-sitehealth/1")
	resp, err := c.Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if !body {
		return resp.StatusCode, ""
	}
	return resp.StatusCode, string(b)
}

// Check looks at the site at base: its front page, each of extra (paths or URLs of the same host: the pages a card touched), and every file those pages link. Never writes (GET only).
func Check(ctx context.Context, c *http.Client, base string, extra ...string) (Report, error) {
	bu, err := url.Parse(base)
	if err != nil || (bu.Scheme != "http" && bu.Scheme != "https") || bu.Hostname() == "" {
		return nil, fmt.Errorf("%q is not a site URL", base)
	}
	if c == nil {
		c = &http.Client{Timeout: 40 * time.Second}
	}
	if bu.Path == "" {
		bu.Path = "/"
	}
	pages := []*url.URL{bu}
	for _, e := range extra {
		if u, err := bu.Parse(e); err == nil && u.Hostname() == bu.Hostname() && u.String() != bu.String() {
			pages = append(pages, u)
		}
	}
	r := Report{}
	var files []string
	for i, p := range pages {
		code, body := get(ctx, c, p.String(), true)
		r[p.String()] = code
		if code != 200 {
			continue
		}
		fs, styles := refs(p, body)
		if i == 0 && styles == 0 {
			r[NoStyle] = 0
		}
		if len(fs) > maxRefs {
			fs = fs[:maxRefs]
		}
		files = append(files, fs...)
	}
	var todo []string
	for _, f := range files {
		if _, done := r[f]; !done {
			r[f] = -1 // reserved: a file linked by two pages is asked once
			todo = append(todo, f)
		}
	}
	codes := make([]int, len(todo)) // each goroutine writes its own slot; the map is written by this goroutine only
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, f := range todo {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, f string) {
			defer wg.Done()
			defer func() { <-sem }()
			codes[i], _ = get(ctx, c, f, false)
		}(i, f)
	}
	wg.Wait()
	for i, f := range todo {
		r[f] = codes[i]
	}
	return r, nil
}

// Bad lists, in words and in order, everything that does not answer 200.
func (r Report) Bad() []string {
	var out []string
	for k, v := range r {
		if v != 200 {
			if k == NoStyle {
				out = append(out, k)
			} else {
				out = append(out, fmt.Sprintf("%s (%s)", k, status(v)))
			}
		}
	}
	sort.Strings(out)
	return out
}

func status(v int) string {
	if v == 0 {
		return "no answer"
	}
	return fmt.Sprint(v)
}

// Broke lists what answered 200 in before and does not now (or is gone): the "compared with the before state" rule.
func Broke(before, after Report) []string {
	var out []string
	for k, v := range before {
		if v == 200 && after[k] != 200 {
			out = append(out, fmt.Sprintf("%s (was 200, now %s)", k, status(after[k])))
		}
	}
	sort.Strings(out)
	return out
}

// Words says what a report comes to, for a person: "N of M files answer 200" or what does not.
func (r Report) Words() string {
	bad := r.Bad()
	if len(bad) == 0 {
		return fmt.Sprintf("the site works: %d URLs answer 200", len(r))
	}
	show := bad
	if len(show) > 6 {
		show = append(append([]string{}, show[:6]...), fmt.Sprintf("and %d more", len(bad)-6))
	}
	return fmt.Sprintf("the site does not work for a visitor: %d of %d URLs do not answer 200 (%s)", len(bad), len(r), strings.Join(show, "; "))
}
