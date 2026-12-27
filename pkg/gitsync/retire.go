package gitsync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// gone holds the copies of deleted projects until the clean-up removes them; no project can have a name with a dot.
const gone = ".gone"

// Retire moves a project's git copies (the bare repository and the view copy, and what a killed helper left beside them) out of the way, so that a new project of the same name starts
// without them. moved says whether there was anything. SweepCopies removes what was moved.
func (s *Store) Retire(ctx context.Context, project string) (moved bool, err error) {
	if !slugRe.MatchString(project) {
		return false, fmt.Errorf("%q cannot name a repository", project)
	}
	if _, err := os.Stat(s.Dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	for _, bare := range []string{filepath.Join(s.Dir, project+".git"), s.viewRepo(project)} {
		m, err := s.retire(ctx, bare)
		moved = moved || m
		if err != nil {
			return moved, fmt.Errorf("the git copy %s could not be moved aside: %w", bare, err)
		}
	}
	return moved, nil
}

// retire is Retire for one copy, holding the lock the script's writers take.
func (s *Store) retire(ctx context.Context, bare string) (bool, error) {
	if err := s.mkdir(filepath.Dir(bare)); err != nil {
		return false, err
	}
	lock, err := os.OpenFile(bare+".lock", os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err := s.adopt(lock.Name()); err != nil {
		return false, err
	}
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, errors.New("a helper of this project is still writing to it")
		case <-time.After(100 * time.Millisecond):
		}
	}
	var there []string
	for _, p := range []string{bare, bare + ".new"} {
		if _, err := os.Lstat(p); err == nil {
			there = append(there, p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	if len(there) == 0 {
		return false, nil
	}
	if err := s.mkdir(filepath.Join(s.Dir, gone)); err != nil {
		return false, err
	}
	aside, err := os.MkdirTemp(filepath.Join(s.Dir, gone), filepath.Base(bare)+"-*")
	if err != nil {
		return false, err
	}
	if err := s.adopt(aside); err != nil {
		return false, err
	}
	for _, p := range there {
		if err := os.Rename(p, filepath.Join(aside, filepath.Base(p))); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *Store) mkdir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return s.adopt(dir)
}

// adopt gives what this process made the owner of the git folder, so that a delete run by hand as root leaves nothing the app cannot open.
func (s *Store) adopt(path string) error {
	fi, err := os.Stat(s.Dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if err := os.Chown(path, int(st.Uid), int(st.Gid)); err != nil && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("run this as the app's own user: %w", err)
	}
	return nil
}

// SweepCopies removes the copies Retire moved aside, and moves to trash (a day folder of the runs' trash) every copy older than keep whose project the database does not know: what an
// earlier delete left, or what is newer than a restored database, which is why it is not removed. projects is asked after the folders are listed, so a copy of a project made meanwhile is
// never taken. One that fails does not stop the others. dry only names them.
func (s *Store) SweepCopies(projects func() (map[string]bool, error), trash string, keep time.Duration, now time.Time, dry bool) (acts []string, err error) {
	var errs []error
	aside, err := os.ReadDir(filepath.Join(s.Dir, gone))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, e := range aside {
		if !dry {
			if err := os.RemoveAll(filepath.Join(s.Dir, gone, e.Name())); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		acts = append(acts, "git copy of a deleted project "+e.Name()+" removed")
	}
	type copyAt struct{ dir, name, project, prefix string }
	var old []copyAt
	for _, d := range []struct{ dir, prefix string }{{s.Dir, "git-"}, {filepath.Join(s.Dir, "view"), "git-view-"}} {
		ents, err := os.ReadDir(d.dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		for _, e := range ents {
			project, ok := strings.CutSuffix(strings.TrimSuffix(e.Name(), ".new"), ".git")
			if !ok || !e.IsDir() || !slugRe.MatchString(project) {
				continue
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) >= keep {
				old = append(old, copyAt{d.dir, e.Name(), project, d.prefix})
			}
		}
	}
	if len(old) == 0 {
		return acts, errors.Join(errs...)
	}
	known, err := projects()
	if err != nil {
		return acts, errors.Join(append(errs, err)...)
	}
	for _, c := range old {
		if known[c.project] {
			continue
		}
		if !dry {
			if err := moveTo(filepath.Join(c.dir, c.name), trash, c.prefix+c.name); err != nil {
				errs = append(errs, fmt.Errorf("move %s to trash: %w", filepath.Join(c.dir, c.name), err))
				continue
			}
		}
		acts = append(acts, "git copy "+c.name+" of no project to trash")
	}
	return acts, errors.Join(errs...)
}

// moveTo moves a folder into dir under name, or the first free name beside it.
func moveTo(path, dir, name string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(dir, name)
	for i := 2; ; i++ {
		if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
			return os.Rename(path, dst)
		}
		dst = filepath.Join(dir, fmt.Sprintf("%s.%d", name, i))
	}
}
