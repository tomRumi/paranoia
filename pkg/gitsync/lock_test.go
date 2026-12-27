package gitsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// PAR-176: the helpers of one project take turns when they write to its repository. The real script runs; only podman is a stand-in that runs the helper's shell on this machine
// (test code: the product never runs git in an agent's tree on the host).
const podmanStandIn = `#!/usr/bin/env bash
set -e
[ "$1" != image ] || exit 0
while [ "$1" != sh ]; do
  case $1 in
    -v) IFS=: read -r src dst _ <<<"$2"; case $dst in /in) in=$src ;; /out) out=$src ;; /work) work=$src ;; /repo) repo=$src ;; esac; shift ;;
    -e) export "${2?}"; shift ;;
  esac
  shift
done
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
code=$3; code=${code//\/tmp\//$tmp/}; code=${code//\/out\//$out/}; code=${code//cd \/in/cd $in}
[ -z "${repo:-}" ] || { code=${code//cd \/work/cd $work}; code=${code//\/repo/$repo}; }
export HELPER_OUT="${out:-}"
sh -c "$code"
[ -z "${STANDIN_AFTER:-}" ] || eval "$STANDIN_AFTER"
[ -z "${STANDIN_MARK:-}" ] || touch "$STANDIN_MARK"
`

// codeHost is a git server over http, as the code host is.
type codeHost struct {
	dir, src string
	url      string
	asks     atomic.Int32 // times the host was asked what it has: every ls-remote and every fetch does
	hang     atomic.Bool  // a fetch is not answered until the caller goes away
	hung     chan struct{}
}

func locked(t *testing.T) (*Store, *codeHost) {
	t.Helper()
	real, err := filepath.Abs("../../ops/git/gitsync.sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(podmanStandIn), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	git2, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	h := &codeHost{dir: t.TempDir(), src: t.TempDir(), hung: make(chan struct{}, 1)}
	git(t, h.src, "init", "-q", "-b", "main")
	git(t, h.src, "commit", "-q", "--allow-empty", "-m", "first")
	backend := &cgi.Handler{Path: git2, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + h.dir, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=bot"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("command=ls-refs")) {
			h.asks.Add(1)
		}
		if h.hang.Load() && bytes.Contains(body, []byte("command=fetch")) {
			h.hung <- struct{}{}
			<-r.Context().Done()
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL
	s := &Store{Script: real, Dir: t.TempDir(), Image: "unused"}
	s.Remote = func(_ context.Context, project string) (Remote, bool, error) {
		return Remote{URL: h.url + "/" + project + ".git", Token: "secret"}, true, nil
	}
	return s, h
}

func (h *codeHost) add(t *testing.T, project string) string {
	t.Helper()
	p := filepath.Join(h.dir, project+".git")
	git(t, h.src, "clone", "-q", "--bare", h.src, p)
	return p
}

// commit puts a new commit on branch of a bare repository (main's tree, on top of the branch, or of main when the branch is new).
func commit(t *testing.T, repo, branch, message string) string {
	t.Helper()
	parent := "main"
	if git(t, repo, "for-each-ref", "refs/heads/"+branch) != "" {
		parent = branch
	}
	c := git(t, repo, "commit-tree", git(t, repo, "rev-parse", "main^{tree}"), "-p", parent, "-m", message)
	git(t, repo, "update-ref", "refs/heads/"+branch, c)
	return c
}

func agentCopy(t *testing.T, s *Store, card string) (work, head string) {
	t.Helper()
	repo, _ := s.Repo("demo")
	work = filepath.Join(t.TempDir(), "work")
	git(t, s.Dir, "clone", "-q", repo, work)
	git(t, work, "checkout", "-q", "-B", Branch(card))
	git(t, work, "commit", "-q", "--allow-empty", "-m", "the agent's work "+card)
	return work, git(t, work, "rev-parse", "HEAD")
}

func pull(ctx context.Context, s *Store, project, card string) error {
	return s.remote(ctx, "pull", project, Branch(card))
}

// holdLock holds a project's lock as another helper would, until the returned func (or the end of the test).
func holdLock(t *testing.T, s *Store, project string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(s.Dir, project+".git.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the lock of %s is not free: %v", project, err)
	}
	release = sync.OnceFunc(func() { f.Close() })
	t.Cleanup(release)
	return release
}

func within(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func together(t *testing.T, calls []func() error) {
	t.Helper()
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, len(calls))
	for i, call := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = call()
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("helper %d: %v", i, err)
		}
	}
}

// A1
func TestTwentyHelpersOfOneProjectAllSucceed(t *testing.T) {
	ctx := context.Background()
	s, h := locked(t)
	host := h.add(t, "demo")
	if err := pull(ctx, s, "demo", "DEMO-0"); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	var calls []func() error
	var checks []func()
	same := func(branch, want string) func() {
		return func() {
			for _, r := range []string{repo, host} {
				if got := git(t, r, "rev-parse", branch); got != want {
					t.Errorf("%s in %s is %s, want %s", branch, r, got, want)
				}
			}
		}
	}
	var updated []string
	for i := 1; i <= 20; i++ {
		card := fmt.Sprintf("DEMO-%d", i)
		switch i % 4 {
		case 0: // a start: the host has the card's branch, the box does not yet
			checks = append(checks, same(Branch(card), commit(t, host, Branch(card), card)))
			calls = append(calls, func() error { return pull(ctx, s, "demo", card) })
		case 1:
			work, head := agentCopy(t, s, card)
			checks = append(checks, same(Branch(card), head))
			calls = append(calls, func() error { return s.TakeBack(ctx, "demo", card, work) })
		case 2:
			commit(t, host, Branch(card), card)
			if err := pull(ctx, s, "demo", card); err != nil {
				t.Fatal(err)
			}
			updated = append(updated, Branch(card))
			calls = append(calls, func() error { _, _, _, err := s.Update(ctx, "demo", card); return err })
		case 3:
			checks = append(checks, same(Branch(card), commit(t, repo, Branch(card), card)))
			calls = append(calls, func() error { return s.remote(ctx, "push", "demo", Branch(card)) })
		}
	}
	main := commit(t, host, "main", "main has moved on")
	together(t, calls)
	for _, check := range checks {
		check()
	}
	for _, branch := range updated {
		git(t, repo, "merge-base", "--is-ancestor", main, branch)
		same(branch, git(t, repo, "rev-parse", branch))()
	}
	if got := git(t, repo, "rev-parse", "main"); got != main {
		t.Errorf("main is %s, want %s", got, main)
	}
}

// A1, and the turn stays short: whoever waited for another's fetch of the same thing does not fetch it again.
func TestTwentyFirstPullsAndTwentyOfTheSameNews(t *testing.T) {
	ctx := context.Background()
	s, h := locked(t)
	host := h.add(t, "demo")
	var calls []func() error
	want := map[string]string{}
	for i := range 20 {
		card := fmt.Sprintf("DEMO-%d", i)
		want[Branch(card)] = commit(t, host, Branch(card), card)
		calls = append(calls, func() error { return pull(ctx, s, "demo", card) })
	}
	together(t, calls)
	repo, ok := s.Repo("demo")
	if !ok {
		t.Fatal("no repository")
	}
	for branch, c := range want {
		if got := git(t, repo, "rev-parse", branch); got != c {
			t.Errorf("%s is %s, want %s", branch, got, c)
		}
	}
	commit(t, host, "main", "main has moved on")
	h.asks.Store(0)
	for i := range calls {
		calls[i] = func() error { return pull(ctx, s, "demo", "DEMO-0") }
	}
	together(t, calls)
	// each asks once before its turn, and only the one that writes fetches
	if n := h.asks.Load(); n != 21 {
		t.Errorf("20 pulls of the same news asked the host %d times, want 21", n)
	}
}

// A2
func TestAKilledHolderBlocksNobody(t *testing.T) {
	s, h := locked(t)
	h.add(t, "demo")
	// what a helper killed while it made the repository leaves behind
	if err := os.MkdirAll(filepath.Join(s.Dir, "demo.git.new", "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.hang.Store(true)
	ctx, kill := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- pull(ctx, s, "demo", "DEMO-1") }()
	select {
	case <-h.hung:
	case err := <-done:
		t.Fatalf("the holder ended before its fetch: %v", err)
	}
	f, err := os.Open(filepath.Join(s.Dir, "demo.git.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		t.Fatal("the fetching helper does not hold the lock")
	}
	kill()
	if err := <-done; err == nil {
		t.Fatal("a killed pull succeeded")
	}
	h.hang.Store(false)
	if err := pull(within(t, 2*time.Second), s, "demo", "DEMO-1"); err != nil {
		t.Fatalf("the next pull: %v", err)
	}
}

// A3
func TestOneProjectDoesNotWaitForAnother(t *testing.T) {
	s, h := locked(t)
	h.add(t, "other")
	holdLock(t, s, "demo")
	if err := pull(within(t, 10*time.Second), s, "other", "OTHER-1"); err != nil {
		t.Fatal(err)
	}
}

// A4
func TestGitsTidyRunsWithoutTheLock(t *testing.T) {
	ctx := context.Background()
	s, h := locked(t)
	host := h.add(t, "demo")
	if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	git(t, repo, "config", "fetch.unpackLimit", "1")
	for i := range 3 {
		commit(t, host, "main", fmt.Sprint("more ", i))
		if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
			t.Fatal(err)
		}
	}
	// a slow tidy: git calls this hook only for stray objects older than its prune limit
	slow := filepath.Join(t.TempDir(), "slow")
	os.WriteFile(slow, []byte("#!/bin/sh\nsleep 5\n"), 0o755)
	stray := filepath.Join(t.TempDir(), "stray")
	os.WriteFile(stray, []byte("stray\n"), 0o644)
	id := git(t, repo, "hash-object", "-w", stray)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(repo, "objects", id[:2], id[2:]), old, old); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "gc.recentObjectsHook", slow)
	git(t, repo, "config", "gc.autoPackLimit", "2")
	packs := func() int {
		p, _ := filepath.Glob(filepath.Join(repo, "objects", "pack", "*.pack"))
		return len(p)
	}
	before := packs()
	if before < 3 {
		t.Fatalf("%d packs: the fetch will not set off a tidy", before)
	}
	commit(t, host, "main", "news")
	began := time.Now()
	if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 4*time.Second {
		t.Errorf("the helper waited for the tidy: %v", d)
	}
	holdLock(t, s, "demo")() // free at once
	if packs() <= 2 {
		t.Error("the tidy was over when the lock was looked at: the test proves nothing")
	}
	// gc.pid is there while the tidy works; it is waited out so that nothing writes while the test's folders are removed
	running := func() bool {
		_, err := os.Stat(filepath.Join(repo, "gc.pid"))
		return err == nil
	}
	for end := time.Now().Add(60 * time.Second); running() || packs() > 2; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the tidy did not join the packs: %d, before %d", packs(), before)
		}
	}
}

// A5
func TestOnlyAHelperWithSomethingToWriteWaits(t *testing.T) {
	ctx := context.Background()
	s, h := locked(t)
	host := h.add(t, "demo")
	commit(t, host, Branch("DEMO-1"), "one")
	if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	work, head := agentCopy(t, s, "DEMO-2")
	release := holdLock(t, s, "demo")
	if err := pull(within(t, 10*time.Second), s, "demo", "DEMO-1"); err != nil {
		t.Errorf("a pull with nothing new: %v", err)
	}
	if err := s.remote(within(t, 10*time.Second), "push", "demo", Branch("DEMO-1")); err != nil {
		t.Errorf("a push: %v", err)
	}
	if _, _, _, err := s.Update(within(t, 10*time.Second), "demo", "DEMO-1"); err != nil {
		t.Errorf("an update with main already in the branch: %v", err)
	}
	mark := filepath.Join(t.TempDir(), "read")
	t.Setenv("STANDIN_MARK", mark)
	done := make(chan error, 1)
	go func() { done <- s.TakeBack(ctx, "demo", "DEMO-2", work) }()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(mark); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the take-back did not read the agent's copy while the lock was held")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("the take-back wrote while another held the lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := git(t, host, "rev-parse", Branch("DEMO-2")); got != head {
		t.Errorf("the host's branch is %s, want %s", got, head)
	}
}

// A6
func TestAWaitThatRunsOutSaysSo(t *testing.T) {
	ctx := context.Background()
	s, h := locked(t)
	host := h.add(t, "demo")
	if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	work, _ := agentCopy(t, s, "DEMO-1")
	commit(t, host, "main", "news")
	holdLock(t, s, "demo")
	const words = "another helper of this project was still writing"
	for name, call := range map[string]func(context.Context) error{
		"pull":      func(c context.Context) error { return pull(c, s, "demo", "DEMO-1") },
		"take-back": func(c context.Context) error { return s.TakeBack(c, "demo", "DEMO-1", work) },
	} {
		c := within(t, 5*time.Second)
		err := call(c)
		var diverged *DivergedError
		if err == nil || !strings.Contains(err.Error(), words) || isUnfit(err) || errors.As(err, &diverged) || c.Err() != nil {
			t.Errorf("%s: %v (context: %v)", name, err, c.Err())
		}
	}
}

// An update with main to bring in waits for its turn, and reads the heads again once it has it.
func TestAnUpdateTakesItsTurn(t *testing.T) {
	ctx := context.Background()
	s, h := locked(t)
	host := h.add(t, "demo")
	commit(t, host, Branch("DEMO-1"), "one")
	if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	commit(t, host, "main", "news")
	if err := pull(ctx, s, "demo", "DEMO-1"); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	release := holdLock(t, s, "demo")
	c := within(t, 5*time.Second)
	if _, _, _, err := s.Update(c, "demo", "DEMO-1"); err == nil || !strings.Contains(err.Error(), "another helper of this project was still writing") || c.Err() != nil {
		t.Errorf("an update while another writes: %v (context: %v)", err, c.Err())
	}
	// the branch moves while the update waits: what it read before its turn no longer holds
	release()
	release = holdLock(t, s, "demo")
	done := make(chan error, 1)
	go func() {
		_, _, _, err := s.Update(ctx, "demo", "DEMO-1")
		done <- err
	}()
	time.Sleep(time.Second)
	moved := commit(t, repo, Branch("DEMO-1"), "moved")
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{moved, git(t, repo, "rev-parse", "main")} {
		git(t, repo, "merge-base", "--is-ancestor", old, Branch("DEMO-1"))
	}
}
