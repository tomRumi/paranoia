package gitsync

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"
)

// A run with no card reads a project's code from a copy of its own, <Dir>/view/<project>.git, so a slow code host never makes a card's run wait for the project repository's lock.

type viewFetch struct {
	done   chan struct{}
	hosted bool
	err    error
}

// refresh brings the view copy up to the host's base branch, waiting at most wait. A fetch that takes longer goes on under life (and the script's 150 s), and whoever asks meanwhile joins it.
func (s *Store) refresh(ctx, life context.Context, project string, wait time.Duration) (hosted bool, err error) {
	s.mu.Lock()
	f := s.fetching[project]
	if f == nil {
		f = &viewFetch{done: make(chan struct{})}
		if s.fetching == nil {
			s.fetching = map[string]*viewFetch{}
		}
		s.fetching[project] = f
		go func() {
			f.hosted, f.err = s.remoteAt(life, "pull", s.viewRepo(project), project, "")
			s.mu.Lock()
			delete(s.fetching, project)
			s.mu.Unlock()
			close(f.done)
		}()
	}
	s.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-f.done:
		return f.hosted, f.err
	case <-t.C:
		return true, errors.New("its code host did not answer in time")
	case <-ctx.Done():
		return true, ctx.Err()
	}
}

func (s *Store) viewRepo(project string) string { return filepath.Join(s.Dir, "view", project+".git") }

// tip is the commit time of main in a bare repository; ok is false when there is none.
func (s *Store) tip(ctx context.Context, bare string) (at int64, ok bool) {
	out, _, err := s.run(ctx, "tip", bare)
	if err != nil {
		return 0, false
	}
	at, err = strconv.ParseInt(out, 10, 64)
	return at, err == nil
}

// Look puts the newest code of the project's base branch that this box can get into work, a folder nobody but this step writes, and says which commit it is. stale is why that may not be the
// newest. commit "" with no error: the project keeps no repository. On an error nothing in work is to be shown. It waits at most wait for the code host.
func (s *Store) Look(ctx, life context.Context, project, work string, wait time.Duration) (commit string, stale, err error) {
	if !slugRe.MatchString(project) {
		return "", nil, fmt.Errorf("%q cannot name a repository", project)
	}
	hosted, stale := s.refresh(ctx, life, project, wait)
	from, newest := "", int64(-1)
	if at, ok := s.tip(ctx, s.viewRepo(project)); ok {
		from, newest = s.viewRepo(project), at
	}
	// a view that was just brought up to the host is the answer; else the newer of it and the project's own repository
	if !(from != "" && hosted && stale == nil) {
		if repo, ok := s.Repo(project); ok {
			if at, ok := s.tip(ctx, repo); ok && at > newest {
				from = repo
			}
		}
	}
	if from == "" {
		return "", nil, stale
	}
	sctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	out, rc, err := s.run(sctx, "snapshot", from, work, s.Image)
	if err != nil {
		return "", stale, s.imageErr(rc, err)
	}
	if !commitRe.MatchString(out) {
		return "", stale, fmt.Errorf("the git helper did not say which commit it put there")
	}
	return out, stale, nil
}
