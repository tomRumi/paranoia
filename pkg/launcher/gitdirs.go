package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// gitMark is left in a workspace's top directory, which no container sees, once its .git directories are gone: the next sweep does not walk it again.
const gitMark = "git-dropped"

// SweepGitDirs deletes every directory named .git under work and state of the workspaces in trash that belong to the cards of mergedUIDs, their check's workspaces too: all of it is on the
// code host. Only a copy in trash is touched: a workspace that stays must stay a clone, or the next wake cannot prepare it. dry only reports. It returns one line per workspace.
func SweepGitDirs(runDir string, mergedUIDs []string, dry bool) ([]string, error) {
	var pres []string
	for _, uid := range mergedUIDs {
		u := unsafeName.ReplaceAllString(uid, "_") + "-"
		pres = append(pres, "ws-"+u, "ws-check-"+u)
	}
	if pres == nil {
		return nil, nil
	}
	var acts []string
	var errs []error
	days, _ := os.ReadDir(filepath.Join(runDir, "trash"))
	for _, d := range days {
		day := filepath.Join(runDir, "trash", d.Name())
		ents, _ := os.ReadDir(day)
		for _, e := range ents {
			if !e.IsDir() || !hasAnyPrefix(e.Name(), pres) {
				continue
			}
			ws := filepath.Join(day, e.Name())
			if _, err := os.Lstat(filepath.Join(ws, gitMark)); err == nil {
				continue
			}
			n, err := dropGit(ws, dry)
			if n > 0 {
				acts = append(acts, fmt.Sprintf("in trash: workspace %s of a merged card: %d .git directories deleted", e.Name(), n))
			}
			if err == nil && !dry {
				err = os.WriteFile(filepath.Join(ws, gitMark), nil, 0o600)
			}
			if err != nil {
				err = fmt.Errorf(".git of %s: %w", e.Name(), err)
				acts = append(acts, err.Error())
				errs = append(errs, err)
			}
		}
	}
	return acts, errors.Join(errs...)
}

func hasAnyPrefix(s string, pres []string) bool {
	for _, p := range pres {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// dropGit deletes the .git directories of the workspace ws and counts them. The agent wrote both trees, so each is its own os.Root and no link is followed.
func dropGit(ws string, dry bool) (n int, err error) {
	var errs []error
	for _, sub := range []string{"work", "state"} {
		dir := filepath.Join(ws, sub)
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			continue
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		dropGitIn(root, ".", dry, &n, &errs)
		root.Close()
	}
	return n, errors.Join(errs...)
}

func dropGitIn(root *os.Root, dir string, dry bool, n *int, errs *[]error) {
	if fi, err := root.Lstat(dir); err == nil && !dry && fi.Mode().Perm()&0o700 != 0o700 {
		_ = root.Chmod(dir, fi.Mode().Perm()|0o700) // if it fails, the open or the delete below says so
	}
	f, err := root.Open(dir)
	if err != nil {
		*errs = append(*errs, err)
		return
	}
	ents, err := f.ReadDir(-1) // not fs.WalkDir: it refuses names that are not UTF-8, which an agent can make
	f.Close()
	if err != nil {
		*errs = append(*errs, err)
	}
	for _, e := range ents {
		if e.Type()&fs.ModeType != fs.ModeDir {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if e.Name() != ".git" {
			dropGitIn(root, p, dry, n, errs)
			continue
		}
		if !dry {
			if err := removeAll(root, p); err != nil {
				*errs = append(*errs, err)
				continue
			}
		}
		*n++
	}
}
