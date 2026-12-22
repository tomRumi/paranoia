package sitehealth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const page = `<html><head><link rel="stylesheet" href="/a.css"><link rel='icon' href=/i.ico><script src="/s.js"></script></head><body><img src="/p.png" srcset="/p2.png 2x"><script src="https://other.example/x.js"></script></body></html>`

func site(t *testing.T, codes map[string]int, front *string) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := codes[r.URL.Path]
		if !ok {
			c = 404
		}
		w.WriteHeader(c)
		if r.URL.Path == "/" {
			w.Write([]byte(*front))
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestCheck(t *testing.T) {
	front := page
	codes := map[string]int{"/": 200, "/a.css": 200, "/i.ico": 200, "/s.js": 200, "/p.png": 200, "/p2.png": 200, "/new": 200}
	base := site(t, codes, &front)
	ctx := context.Background()
	before, err := Check(ctx, nil, base)
	if err != nil || len(before) != 6 || len(before.Bad()) != 0 {
		t.Fatalf("healthy site: %v %v", before, err) // page + css + ico + js + img + srcset; the foreign host is not ours
	}
	codes["/a.css"] = 403 // the M6.3 case: a stylesheet the web server refuses
	after, _ := Check(ctx, nil, base)
	if b := after.Bad(); len(b) != 1 || !strings.Contains(b[0], "/a.css (403)") {
		t.Fatalf("403 not found: %v", b)
	}
	if b := Broke(before, after); len(b) != 1 || !strings.Contains(b[0], "was 200, now 403") {
		t.Fatalf("not compared with before: %v", b)
	}
	if !strings.Contains(after.Words(), "does not work for a visitor") {
		t.Fatal(after.Words())
	}
	codes["/a.css"] = 200
	front = strings.Replace(page, `<link rel="stylesheet" href="/a.css">`, "", 1)
	if b, _ := Check(ctx, nil, base); len(b.Bad()) != 1 || b.Bad()[0] != NoStyle {
		t.Fatalf("an unstyled page passes: %v", b.Bad())
	}
	front = page
	codes["/new"] = 404 // a page the card touched
	if b, _ := Check(ctx, nil, base, "/new"); len(b.Bad()) != 1 || !strings.Contains(b.Bad()[0], "/new (404)") {
		t.Fatalf("touched page: %v", b.Bad())
	}
	if _, err := Check(ctx, nil, "ftp://x"); err == nil {
		t.Fatal("a non-site URL passed")
	}
}

// Many linked files are asked at once; run with -race (the first version wrote the map from two goroutines and crashed on a real site with 42 files).
func TestManyFilesAtOnce(t *testing.T) {
	var b strings.Builder
	codes := map[string]int{"/": 200}
	for i := 0; i < 60; i++ {
		p := "/f" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".js"
		b.WriteString(`<script src="` + p + `"></script>`)
		codes[p] = 200
	}
	b.WriteString(`<link rel="stylesheet" href="/s.css">`)
	codes["/s.css"] = 403
	front := b.String()
	r, _ := Check(context.Background(), nil, site(t, codes, &front))
	if len(r) != 62 || len(r.Bad()) != 1 {
		t.Fatalf("%d urls, bad %v", len(r), r.Bad())
	}
}
