package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// cachePaths are the directories of a workspace's /state that hold only what a run can build again (PAR-82, the owner's list): they are deleted the moment the card is Done, not kept
// in trash. go: GOCACHE and GOTMPDIR of testdb. home/.cache: tools' caches under HOME. home/go/pkg/mod: Go's modules where the image sets no GOPATH. ui: ci/ui/run.sh.
var cachePaths = []string{"go", "home/.cache", "home/go/pkg/mod", "ui"}

// dropCachesUnless is dropCaches for a workspace no container holds (held nil: nothing is held). A held one keeps everything until a later sweep.
func dropCachesUnless(held func(ws string) bool, runDir, name string, dry bool) (string, error) {
	if held != nil && held(name) {
		return fmt.Sprintf("workspace %s: caches stay while a container holds it", name), nil
	}
	return dropCaches(runDir, name, dry)
}

// dropCaches deletes the caches of the workspace <runDir>/name and returns the line that says so ("" when there was nothing). The agent wrote /state, so os.Root is opened on /state
// (a link there cannot reach /work), and a cache path with a link anywhere in it is left alone. dry only reports.
func dropCaches(runDir, name string, dry bool) (string, error) {
	state := filepath.Join(runDir, name, "state")
	if fi, err := os.Lstat(state); err != nil || !fi.IsDir() {
		return "", nil
	}
	root, err := os.OpenRoot(state)
	if err != nil {
		return "", fmt.Errorf("caches of %s: %w", name, err)
	}
	defer root.Close()
	var found []string
	var errs []error
	for _, p := range cachePaths {
		if !realDir(root, p, dry) {
			continue
		}
		if !dry {
			if err := removeAll(root, p); err != nil {
				errs = append(errs, fmt.Errorf("cache %s of %s: %w", p, name, err))
				continue
			}
		}
		found = append(found, p)
	}
	if layers, err := dropLayers(filepath.Join(runDir, name), dry); err != nil {
		errs = append(errs, fmt.Errorf("layers of %s: %w", name, err))
	} else if layers {
		found = append(found, layersDir)
	}
	if found == nil {
		return "", errors.Join(errs...)
	}
	return fmt.Sprintf("workspace %s: caches deleted (%s)", name, strings.Join(found, ", ")), errors.Join(errs...)
}

// realDir says whether p is there under root with every part of it a directory, not a link. A parent the agent made unwritable or unsearchable is opened up on the way.
func realDir(root *os.Root, p string, dry bool) bool {
	at := "."
	for _, part := range strings.Split(p, "/") {
		if fi, err := root.Lstat(at); err == nil && !dry && fi.Mode().Perm()&0o700 != 0o700 {
			_ = root.Chmod(at, fi.Mode().Perm()|0o700) // if it fails, the Lstat or the delete below says so
		}
		at = filepath.Join(at, part)
		if fi, err := root.Lstat(at); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// removeAll is Root.RemoveAll for a tree with read-only directories (Go's module cache), which a plain delete cannot empty. No link is followed.
func removeAll(root *os.Root, p string) error {
	writable(root, p)
	return root.RemoveAll(p)
}

// writable makes dir and every directory under it writable by the owner. What cannot be changed or read is left to the delete to report.
func writable(root *os.Root, dir string) {
	_ = root.Chmod(dir, 0o700)
	f, err := root.Open(dir)
	if err != nil {
		return
	}
	ents, _ := f.ReadDir(-1) // not fs.WalkDir: it refuses names that are not UTF-8, which an agent can make
	f.Close()
	for _, e := range ents {
		if e.Type()&fs.ModeType == fs.ModeDir {
			writable(root, filepath.Join(dir, e.Name()))
		}
	}
}
