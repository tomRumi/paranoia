package diskguard

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

const walkers = 8 // folders of one tree counted at once

type inode struct{ dev, ino uint64 }

// walker adds up what files take on the disk of the run folder: every inode once, however many names or folders lead to it, and nothing of another filesystem.
type walker struct {
	runDir string
	dev    uint64
	mu     sync.Mutex
	seen   map[inode]bool // of every file too: one that is moved while the count runs is reached twice
}

func newWalker(runDir string) (*walker, error) {
	fi, err := os.Stat(runDir)
	if err != nil {
		return nil, err
	}
	return &walker{runDir: runDir, dev: uint64(fi.Sys().(*syscall.Stat_t).Dev), seen: map[inode]bool{}}, nil
}

// count is the bytes of fi when it is on the disk and not yet counted.
func (w *walker) count(fi fs.FileInfo) (int64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || uint64(st.Dev) != w.dev {
		return 0, false
	}
	k := inode{uint64(st.Dev), uint64(st.Ino)}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen[k] {
		return 0, false
	}
	w.seen[k] = true
	return st.Blocks * 512, true
}

func (w *walker) file(path string) int64 {
	fi, err := os.Lstat(path)
	if err != nil || fi.IsDir() {
		return 0
	}
	n, _ := w.count(fi)
	return n
}

// overlayWork is overlay's own scratch folder, <workspace>/layers/<base>/<n>/work: it must not be touched while it is mounted. Only the launcher writes a workspace's top,
// so an agent cannot make such a folder to hide what it writes.
func (w *walker) overlayWork(path string) bool {
	rel, err := filepath.Rel(w.runDir, path)
	p := strings.Split(rel, string(filepath.Separator))
	return err == nil && len(p) == 5 && p[1] == "layers" && p[4] == "work"
}

// tree is the bytes under dir. An error is the context's: the sum is then only a lower bound.
func (w *walker) tree(ctx context.Context, dir string) (int64, error) {
	var sum atomic.Int64
	err := w.add(ctx, dir, &sum)
	return sum.Load(), err
}

// add puts the bytes under dir on sum as it finds them, several folders at once. It goes through os.Root, so no link an agent puts there
// leads a read or a chmod out of dir. What cannot be read counts nothing.
func (w *walker) add(ctx context.Context, dir string, sum *atomic.Int64) error {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	var mu sync.Mutex
	more := sync.NewCond(&mu)
	todo, busy := []string{"."}, 0
	push := func(rel string) {
		mu.Lock()
		defer mu.Unlock()
		todo = append(todo, rel)
		more.Signal()
	}
	var wg sync.WaitGroup
	for range walkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			for {
				for len(todo) == 0 && busy > 0 {
					more.Wait()
				}
				if len(todo) == 0 || ctx.Err() != nil {
					more.Broadcast()
					return
				}
				rel := todo[len(todo)-1]
				todo = todo[:len(todo)-1]
				busy++
				mu.Unlock()
				w.folder(ctx, root, dir, rel, sum, push)
				mu.Lock()
				busy--
				more.Broadcast()
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// folder counts one folder and its files and hands its sub-folders to push.
func (w *walker) folder(ctx context.Context, root *os.Root, dir, rel string, sum *atomic.Int64, push func(string)) {
	fi, err := root.Lstat(rel)
	if err != nil || !fi.IsDir() {
		return
	}
	n, fresh := w.count(fi)
	if !fresh {
		return
	}
	sum.Add(n)
	// the agent can take the owner's read bits from a folder of its own to hide what is in it
	if fi.Mode().Perm()&0o500 != 0o500 {
		_ = root.Chmod(rel, fi.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)|0o500)
	}
	// a root of the folder itself: a file is then looked up by its name alone, however deep it lies
	here, err := root.OpenRoot(rel)
	if err != nil {
		return
	}
	defer here.Close()
	f, err := here.Open(".")
	if err != nil {
		return
	}
	defer f.Close()
	for {
		ents, err := f.ReadDir(512) // not fs.WalkDir: it refuses names that are not UTF-8
		for _, e := range ents {
			if ctx.Err() != nil {
				return
			}
			if e.IsDir() {
				if p := filepath.Join(rel, e.Name()); !w.overlayWork(filepath.Join(dir, p)) {
					push(p)
				}
				continue
			}
			if fi, err := here.Lstat(e.Name()); err == nil && !fi.IsDir() {
				n, _ := w.count(fi)
				sum.Add(n)
			}
		}
		if err != nil || len(ents) == 0 {
			return
		}
	}
}
