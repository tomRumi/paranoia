package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheEndOfTheLogGoesOnTheBranchesMergeRequest(t *testing.T) {
	var path, auth, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			var in struct{ Body string }
			json.NewDecoder(r.Body).Decode(&in)
			path, auth, body = r.URL.Path, r.Header.Get("Authorization"), in.Body
			w.WriteHeader(201)
			fmt.Fprint(w, `{}`)
		case r.URL.Query().Get("page") == "1":
			fmt.Fprint(w, `[{"number":7,"head":{"ref":"card/X-1"}}]`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	defer srv.Close()
	var log strings.Builder
	for i := 1; i <= 500; i++ {
		fmt.Fprintf(&log, "log line %d\n", i)
	}
	file := filepath.Join(t.TempDir(), "job.log")
	os.WriteFile(file, []byte(log.String()), 0o600)
	env := map[string]string{"FJ_URL": srv.URL, "REPO": "o/r", "BRANCH": "card/X-1", "SHA": strings.Repeat("a", 40), "JOB": "quick", "TOKEN": "t"}
	get := func(k string) string { return env[k] }
	if n, err := post(file, get, 1, 0); n != 7 || err != nil {
		t.Fatalf("post: %d %v", n, err)
	}
	if path != "/api/v1/repos/o/r/issues/7/comments" || auth != "token t" {
		t.Fatalf("posted to %s as %q", path, auth)
	}
	if !strings.HasPrefix(body, "<!-- ci-log sha="+env["SHA"]+" job=quick -->\n") || !strings.Contains(body, "log line 500\n") || !strings.Contains(body, "log line 301\n") || strings.Contains(body, "log line 300\n") {
		t.Fatalf("the comment is not the marked last 200 lines: %.200q", body)
	}
	env["BRANCH"] = "card/X-2"
	if _, err := post(file, get, 1, 0); err == nil {
		t.Fatal("no open request and no error")
	}
}
