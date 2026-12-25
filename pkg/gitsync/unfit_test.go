package gitsync

import (
	"context"
	"errors"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A take-back that asking again cannot mend says so (Unfit): these run with no helper container. The script is the real one but for `takeback` and `prepare`, whose helper is played on the host
// (the bundle's fetch is the same `fetch -q` into the bare repository); pull and push go over http to a git server on this machine, as to the code host.
func offBox(t *testing.T) (s *Store, host, work string) {
	t.Helper()
	real, _ := filepath.Abs("../../ops/git/gitsync.sh")
	script := filepath.Join(t.TempDir(), "gitsync.sh")
	os.WriteFile(script, []byte("#!/bin/sh\ncase \"$1\" in\n"+
		"takeback) git --git-dir=\"$2\" fetch -q \"$3\" \"refs/heads/$5:refs/heads/$5\" && echo \"$5\" ;;\n"+
		"prepare) cd \"$3\" && git fetch -q \"$2\" \"+refs/heads/$5:refs/remotes/origin/$5\" && { git -c user.name=t -c user.email=t@t merge -q --no-edit \"origin/$5\" >/dev/null || { echo CONFLICT; exit 3; }; } ;;\n"+
		"*) exec "+real+" \"$@\" ;;\nesac\n"), 0o755)
	hosted := t.TempDir()
	s = &Store{Script: script, Dir: t.TempDir(), Image: "unused"}
	if err := s.Init(context.Background(), "demo", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	git(t, src, "init", "-q", "-b", "main")
	git(t, src, "commit", "-q", "--allow-empty", "-m", "first")
	host = filepath.Join(hosted, "demo.git")
	git(t, src, "clone", "-q", "--bare", src, host)
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&cgi.Handler{Path: path, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + hosted, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=bot"}})
	t.Cleanup(srv.Close)
	s.Remote = func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: srv.URL + "/demo.git", Token: "secret"}, true, nil
	}
	if err := s.remote(context.Background(), "pull", "demo", "card/DEMO-1"); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	work = filepath.Join(t.TempDir(), "work")
	git(t, src, "clone", "-q", repo, work)
	git(t, work, "checkout", "-q", "-B", "card/DEMO-1")
	git(t, work, "commit", "-q", "--allow-empty", "-m", "the agent's work")
	return s, host, work
}

// hostCommit is someone else pushing to the card's branch on the host.
func hostCommit(t *testing.T, host string) {
	t.Helper()
	c := git(t, host, "commit-tree", git(t, host, "rev-parse", "main^{tree}"), "-p", "main", "-m", "a person's commit")
	git(t, host, "update-ref", "refs/heads/card/DEMO-1", c)
}

func isUnfit(err error) bool {
	var u interface{ Unfit() bool }
	return errors.As(err, &u) && u.Unfit()
}

func TestATakeBackThatCannotBeRepeatedIsUnfit(t *testing.T) {
	ctx := context.Background()
	t.Run("the host rejects the push", func(t *testing.T) {
		s, host, work := offBox(t)
		hostCommit(t, host)
		for range 2 { // asking again fails the same way
			if err := s.TakeBack(ctx, "demo", "DEMO-1", work); !isUnfit(err) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("%v", err)
			}
		}
	})
	t.Run("a hook on the host is the host's to fix", func(t *testing.T) {
		s, host, work := offBox(t)
		hook := filepath.Join(host, "hooks", "pre-receive")
		os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755)
		err := s.TakeBack(ctx, "demo", "DEMO-1", work)
		if err == nil || isUnfit(err) {
			t.Fatalf("%v", err)
		}
		os.Remove(hook)
		if err := s.TakeBack(ctx, "demo", "DEMO-1", work); err != nil {
			t.Fatalf("taking it back again works once the host is mended: %v", err)
		}
	})
	t.Run("the card branch moved on", func(t *testing.T) {
		s, host, work := offBox(t)
		hostCommit(t, host)
		if err := s.remote(ctx, "pull", "demo", "card/DEMO-1"); err != nil {
			t.Fatal(err)
		}
		if err := s.TakeBack(ctx, "demo", "DEMO-1", work); !isUnfit(err) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("the copy is gone", func(t *testing.T) {
		s, _, work := offBox(t)
		os.RemoveAll(work)
		if err := s.TakeBack(ctx, "demo", "DEMO-1", work); !isUnfit(err) {
			t.Fatalf("%v", err)
		}
	})
}

// After the host rejected the push, the agent's next run can start: the box's branch is set aside and the host's commits are merged into the copy that holds the agent's work. Another
// agent's copy does not hold it, so it is refused as before.
func TestARejectedPushStillLetsTheAgentRunAgain(t *testing.T) {
	ctx := context.Background()
	s, host, work := offBox(t)
	hostCommit(t, host)
	if err := s.TakeBack(ctx, "demo", "DEMO-1", work); !isUnfit(err) {
		t.Fatalf("%v", err)
	}
	repo, _ := s.Repo("demo")
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", filepath.Join(t.TempDir(), "another"), false); err == nil || !strings.Contains(err.Error(), "both moved on") {
		t.Fatalf("another agent's copy: %v", err)
	}
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", work, false); err != nil {
		t.Fatalf("the agent's next run: %v", err)
	}
	if err := s.TakeBack(ctx, "demo", "DEMO-1", work); err != nil {
		t.Fatalf("the next take-back: %v", err)
	}
	for _, want := range []string{"the agent's work", "a person's commit"} {
		if log := git(t, host, "log", "--format=%s", "card/DEMO-1"); !strings.Contains(log, want) {
			t.Errorf("the host's branch lacks %q:\n%s", want, log)
		}
	}
	if git(t, repo, "rev-parse", "card/DEMO-1") != git(t, host, "rev-parse", "card/DEMO-1") {
		t.Error("the box and the host disagree")
	}
	kept := func() string { return git(t, repo, "for-each-ref", "refs/unpushed") }
	if gone, err := s.Forget(ctx, "demo", map[string]bool{"DEMO-10": true}, false); err != nil || len(gone) != 0 || kept() == "" {
		t.Fatalf("another card's Done: %v %v", gone, err)
	}
	if gone, err := s.Forget(ctx, "demo", map[string]bool{"DEMO-1": true}, true); err != nil || len(gone) != 1 || kept() == "" {
		t.Fatalf("a dry run: %v %v", gone, err)
	}
	if gone, err := s.Forget(ctx, "demo", map[string]bool{"DEMO-1": true}, false); err != nil || len(gone) != 1 || kept() != "" {
		t.Fatalf("the card is Done: %v %v", gone, err)
	}
}
