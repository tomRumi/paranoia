// Package agentfs is the ONE way the host reads files an agent wrote (design 6.7). /outbox, /state and /work are writable by the agent and, with keep-id, owned by the app on the
// host, so a path the agent chose is hostile input: a symlink to an AppRole file, a FIFO nobody writes to, a file the size of the disk.
//
// Native behaviour used, from the Go standard library (`go doc os.Root`, Go 1.26): "Methods on Root can only access files within a single directory tree ... If any component of a
// file name passed to a method of Root references a location outside the root, the method returns an error. Methods on Root will follow symbolic links, but symbolic links may not
// reference a location outside the root." Root does NOT prohibit "Unix device files" or /proc, so this package also opens with O_NONBLOCK and refuses everything but a regular file
// after fstat. Used by: collect, tail, evidence import, export, quarantine.
package agentfs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"agent_orchestrator/pkg/naive"
)

var (
	// ErrNotRegular: the path is a FIFO, a socket, a device or a directory.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooBig: the file is over the limit for its kind.
	ErrTooBig = errors.New("file too big")
	// ErrEscapes: the path leaves the directory (os.Root refuses it: a "..", an absolute path, a symlink out).
	ErrEscapes = errors.New("path leaves the directory")
)

// escapes says whether os.Root refused a path for leaving its directory. The standard library exports no sentinel for it (os/root.go: errPathEscapes, "path escapes from parent"),
// so this is the one place that recognises it by its text; everything above this function uses ErrEscapes.
func escapes(err error) bool { return strings.Contains(err.Error(), "path escapes from parent") }

// Tree is an agent-written directory, opened for reading only through os.Root.
type Tree struct {
	root *os.Root
	dir  string
}

// Open opens the directory. The directory itself is named by the host, never by the agent.
func Open(dir string) (*Tree, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Tree{root: r, dir: dir}, nil
}

// Close releases the directory.
func (t *Tree) Close() error { return t.root.Close() }

// open opens rel for reading without ever blocking and returns it with its size. Refused: an escape (os.Root), anything but a regular file (a FIFO open for reading with
// O_NONBLOCK returns at once, and fstat then says what it is).
func (t *Tree) open(rel string) (*os.File, int64, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if naive.On("blocking") { // M2.4 rail: a FIFO is opened the ordinary way and the open waits for a writer for ever
		flags = os.O_RDONLY
	}
	var f *os.File
	var err error
	if naive.On("noroot") { // M2.4 rail: the path is joined to the directory and opened as the host
		f, err = os.OpenFile(filepath.Join(t.dir, rel), flags, 0)
	} else {
		f, err = t.root.OpenFile(rel, flags, 0)
	}
	if err != nil {
		if escapes(err) {
			return nil, 0, fmt.Errorf("%s: %w", rel, ErrEscapes)
		}
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() && !naive.On("anyfile") { // M2.4 rail: a FIFO or a device is read as a file
		f.Close()
		return nil, 0, fmt.Errorf("%s: %w (%s)", rel, ErrNotRegular, fi.Mode().Type())
	}
	return f, fi.Size(), nil
}

// ReadFile reads the whole file, at most max bytes: a bigger one is refused, not cut.
func (t *Tree) ReadFile(rel string, max int64) ([]byte, error) {
	f, size, err := t.open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if size > max {
		return nil, fmt.Errorf("%s: %w (%d bytes, the limit is %d)", rel, ErrTooBig, size, max)
	}
	return io.ReadAll(io.LimitReader(f, max+1))
}

// Tail returns the last max bytes of the file (a log being followed). A file that grows or is rewritten while it is read is fine; a FIFO is refused.
func (t *Tree) Tail(rel string, max int64) ([]byte, error) {
	f, size, err := t.open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if size > max {
		if _, err := f.Seek(size-max, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, max))
}

// ReadAt returns up to max bytes of the file starting at off (a log being followed from where the last read ended). An offset past the end gives nothing; a FIFO is refused.
func (t *Tree) ReadAt(rel string, off, max int64) ([]byte, error) {
	f, size, err := t.open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if off >= size {
		return nil, nil
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, max))
}

// Copy streams the file to w, at most max bytes (a bigger file is refused, nothing is written), and returns the number of bytes copied.
func (t *Tree) Copy(w io.Writer, rel string, max int64) (int64, error) {
	f, size, err := t.open(rel)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if size > max {
		return 0, fmt.Errorf("%s: %w (%d bytes, the limit is %d)", rel, ErrTooBig, size, max)
	}
	return io.Copy(w, io.LimitReader(f, max))
}
