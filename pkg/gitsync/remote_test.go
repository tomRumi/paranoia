package gitsync

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// script runs ops/git/gitsync.sh itself (no helper container: pull and push touch only the bare repositories). The "host" here is a bare repository addressed by path; the product
// itself only lets an http(s) address through (Store.remote), the script's rule is the same for both.
func script(t *testing.T, args ...string) (string, error) {
	t.Helper()
	sc, _ := filepath.Abs("../../ops/git/gitsync.sh")
	out, err := exec.Command(sc, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func hostWithCard(t *testing.T) (host string) {
	t.Helper()
	host = filepath.Join(t.TempDir(), "host.git")
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("a\n"), 0o644)
	if _, err := script(t, "init", host, src); err != nil {
		t.Fatal(err)
	}
	git(t, host, "branch", "card/C-1", "main")
	return host
}

// commitOn adds one commit to branch in a bare repository (the test plays whoever moved it: an agent through take-back, or someone on the host).
func commitOn(t *testing.T, bare, branch, file string) string {
	t.Helper()
	w := t.TempDir()
	git(t, w, "clone", "-q", "-b", branch, bare, ".")
	os.WriteFile(filepath.Join(w, file), []byte(file+"\n"), 0o644)
	git(t, w, "add", file)
	git(t, w, "commit", "-qm", file)
	git(t, w, "push", "-q", "origin", branch)
	return git(t, w, "rev-parse", "HEAD")
}

// LLD 4.2: with the project's repository on the code host, main comes from the host, the card's branch comes from it when the host is ahead, and goes to it after a take-back;
// a branch that moved on both sides is an error in words, never a forced overwrite either way.
func TestPullAndPushKeepTheBoxAndTheCodeHostInStep(t *testing.T) {
	host := hostWithCard(t)
	box := filepath.Join(t.TempDir(), "p.git") // not there yet: pull makes it
	if _, err := script(t, "pull", box, host, "card/C-1"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"main", "card/C-1"} {
		if git(t, box, "rev-parse", b) != git(t, host, "rev-parse", b) {
			t.Fatalf("after pull, %s differs from the host", b)
		}
	}
	if _, err := script(t, "pull", box, host, "card/NONE"); err != nil { // a card the host has no branch for yet: main only
		t.Fatalf("pull of a card without a branch on the host: %v", err)
	}
	git(t, host, "branch", "trunk", "card/C-1") // a project whose base branch is not called main: the box's main is the host's base
	trunk := commitOn(t, host, "trunk", "trunk.txt")
	other := filepath.Join(t.TempDir(), "q.git")
	if _, err := script(t, "pull", other, host, "card/C-1", "trunk"); err != nil || git(t, other, "rev-parse", "main") != trunk {
		t.Fatalf("pull with the base trunk did not make the host's trunk this box's main: %v", err)
	}
	ahead := commitOn(t, box, "card/C-1", "agent.txt") // what a take-back brings
	if _, err := script(t, "pull", box, host, "card/C-1"); err != nil || git(t, box, "rev-parse", "card/C-1") != ahead {
		t.Fatalf("pull lost the box's own commit (box ahead of the host): %v", err)
	}
	if _, err := script(t, "push", box, host, "card/C-1"); err != nil || git(t, host, "rev-parse", "card/C-1") != ahead {
		t.Fatalf("push did not bring the card's branch to the host: %v", err)
	}
	onHost := commitOn(t, host, "card/C-1", "owner.txt") // someone moves the branch on the host
	if _, err := script(t, "pull", box, host, "card/C-1"); err != nil || git(t, box, "rev-parse", "card/C-1") != onHost {
		t.Fatalf("pull did not bring the host's newer branch: %v", err)
	}
	commitOn(t, host, "card/C-1", "host2.txt")
	commitOn(t, box, "card/C-1", "box2.txt")
	out, err := script(t, "pull", box, host, "card/C-1")
	if err == nil || !strings.Contains(out, "both moved on") {
		t.Fatalf("a branch that moved on both sides: %v %q", err, out)
	}
	if out, err := script(t, "push", box, host, "card/C-1"); err == nil {
		t.Fatalf("a push over the host's newer commit was not refused: %q", out)
	}
	commitOn(t, host, "main", "merged.txt") // main moves only on the host: the box follows
	if _, err := script(t, "pull", box, host, "card/NONE"); err != nil || git(t, box, "rev-parse", "main") != git(t, host, "rev-parse", "main") {
		t.Fatalf("main did not follow the host: %v", err)
	}
}

// The token reaches git through its environment, never its command line, and an error never carries it; an address that is not http(s) is refused before anything runs.
func TestTheCodeHostTokenStaysOffTheCommandLine(t *testing.T) {
	d := t.TempDir()
	stub := filepath.Join(d, "gitsync.sh")
	os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\" > "+d+"/args\necho \"$GIT_CONFIG_KEY_0=$GIT_CONFIG_VALUE_0\" > "+d+"/env\necho \"fatal: refused, $GIT_CONFIG_VALUE_0\" >&2\nexit 1\n"), 0o755)
	url := "https://code.example/o/p.git"
	s := &Store{Script: stub, Dir: d, Image: "img", Remote: func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: url, Token: "tok-s3cret"}, true, nil
	}}
	_, err := s.Prepare(context.Background(), "demo", "C-1", t.TempDir(), false)
	if err == nil || strings.Contains(err.Error(), "tok-s3cret") {
		t.Fatalf("the error of a failed pull: %v", err)
	}
	args, _ := os.ReadFile(filepath.Join(d, "args"))
	env, _ := os.ReadFile(filepath.Join(d, "env"))
	if string(args) != "pull "+filepath.Join(d, "demo.git")+" "+url+" card/C-1 main\n" || strings.Contains(string(args), "s3cret") {
		t.Errorf("the script's command line: %q", args)
	}
	if string(env) != "http.extraHeader=Authorization: token tok-s3cret\n" {
		t.Errorf("the script's environment: %q", env)
	}
	// a host whose git takes the token as HTTP basic with a user name (GitHub: x-access-token): the header is basic, and neither the token nor its encoded form is in an error
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:tok-s3cret"))
	s.Remote = func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: url, Token: "tok-s3cret", User: "x-access-token"}, true, nil
	}
	_, err = s.Prepare(context.Background(), "demo", "C-1", t.TempDir(), false)
	if err == nil || strings.Contains(err.Error(), "tok-s3cret") || strings.Contains(err.Error(), strings.TrimPrefix(basic, "Basic ")) {
		t.Fatalf("the error of a failed pull with basic: %v", err)
	}
	if env, _ := os.ReadFile(filepath.Join(d, "env")); string(env) != "http.extraHeader=Authorization: "+basic+"\n" {
		t.Errorf("the script's environment with basic: %q", env)
	}
	s.Remote = func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: url, Token: "tok-s3cret"}, true, nil
	}
	url = "file:///etc"
	if _, err := s.Prepare(context.Background(), "demo", "C-1", t.TempDir(), false); err == nil || !strings.Contains(err.Error(), "must be https") {
		t.Errorf("a file: address: %v", err)
	}
	s.Remote = func(context.Context, string) (Remote, bool, error) { return Remote{}, false, nil } // a project without a code host: the bare repository only, nothing asked of the script
	os.Remove(filepath.Join(d, "args"))
	if _, err := s.Prepare(context.Background(), "demo", "C-1", t.TempDir(), false); err != nil {
		t.Errorf("a project without a code host and without a repository: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, "args")); err == nil {
		t.Error("the script ran for a project without a code host or repository")
	}
}

// A2.4: the bot token goes only to https, or to http on this machine (the code host on the loopback); an http address of another host would carry it in clear.
func TestTheCodeHostAddressMustBeHTTPSOrLoopback(t *testing.T) {
	for url, ok := range map[string]bool{"https://code.example/o/p.git": true, "http://127.0.0.1:3030/o/p.git": true, "http://localhost/o/p.git": true, "http://[::1]:3030/o/p.git": true,
		"http://code.example/o/p.git": false, "http://127.0.0.1.example.com/o/p.git": false, "ssh://git@code.example/o/p.git": false, "file:///etc": false, "https:///x": false, "": false} {
		if err := checkRemoteURL("demo", url); (err == nil) != ok {
			t.Errorf("%q: allowed = %v, want %v (%v)", url, err == nil, ok, err)
		}
	}
}

// A2.4: git never follows a redirect of the code host (by default it follows the first), so the token header cannot be sent on to another host.
func TestPullDoesNotFollowARedirectOfTheCodeHost(t *testing.T) {
	var hits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); http.NotFound(w, r) }))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+r.URL.Path+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	defer first.Close()
	box := filepath.Join(t.TempDir(), "p.git")
	if out, err := script(t, "pull", box, first.URL+"/o/p.git", "card/C-1"); err == nil {
		t.Fatalf("a pull through a redirect succeeded: %s", out)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the redirect target got %d requests", n)
	}
}

// The record of a card's changes is capped. A change over the cap is a shorter record that says so, never an error: the error kept a finished card Blocked after every take-back
// (PAR-53, 214 KB). The cap counts bytes, so it may fall inside a letter: what comes back is still text the database takes.
func TestTheRecordOfALargeChangeIsCutAndSaysSo(t *testing.T) {
	dir := t.TempDir()
	host := hostWithCard(t)
	os.Rename(host, filepath.Join(dir, "p.git"))
	w := t.TempDir()
	git(t, w, "clone", "-q", "-b", "card/C-1", filepath.Join(dir, "p.git"), ".")
	os.WriteFile(filepath.Join(w, "big.txt"), []byte(strings.Repeat(strings.Repeat("é", 40)+"\n", 20000)), 0o644) // 1.6 MB: more than a pipe holds
	git(t, w, "add", "big.txt")
	git(t, w, "commit", "-qm", "big")
	git(t, w, "push", "-q", "origin", "card/C-1")
	sc, _ := filepath.Abs("../../ops/git/gitsync.sh")
	d, err := (&Store{Script: sc, Dir: dir}).Diff(context.Background(), "p", "C-1")
	if err != nil {
		t.Fatalf("a large change is an error: %v", err)
	}
	if !strings.Contains(d, "+++ b/big.txt") || len(d) < 199000 || len(d) > 200300 || !utf8.ValidString(d) {
		t.Fatalf("the record is not the change's first 200000 bytes as text: %d bytes, valid %v", len(d), utf8.ValidString(d))
	}
	if !strings.HasSuffix(d, "[cut: this record holds the first 200000 bytes of the change; the branch holds all of it]") {
		t.Fatalf("the record does not say that it is cut: %q", d[len(d)-120:])
	}
}
