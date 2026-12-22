package configexport

// The export as one file (the Settings page's download and upload): a gzip'd tar of exactly the files Files gives, at their paths. The same files give the same bytes (sorted,
// no time, no owner), so two downloads of an unchanged configuration are equal.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strings"
	"syscall"
	"time"
)

// MaxBundle bounds a bundle unpacked (every file together): a real configuration is well under a megabyte, so this only stops a gzip bomb.
const MaxBundle = 32 << 20

// Pack is the bundle of files.
func Pack(files map[string][]byte) ([]byte, error) {
	if err := validPaths(files); err != nil {
		return nil, err
	}
	names := sortedPaths(files)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	t := tar.NewWriter(z)
	for _, n := range names {
		if err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o644, Size: int64(len(files[n])), Format: tar.FormatPAX}); err != nil {
			return nil, err
		}
		if _, err := t.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := t.Close(); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Unpack reads a bundle back. It refuses, in words, what Pack never writes: a path that is not one the export owns (an absolute path, a "..", any other file), a link, a path
// twice, more than MaxBundle bytes. Directory entries (another tool's tar) are skipped.
func Unpack(r io.Reader) (map[string][]byte, error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("this is not a config export (.tar.gz): %v", err)
	}
	t := tar.NewReader(z)
	out, total := map[string][]byte{}, int64(0)
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("this is not a config export (.tar.gz): %v", err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch {
		case h.Typeflag == tar.TypeDir:
			continue
		case h.Typeflag != tar.TypeReg:
			return nil, fmt.Errorf("the export holds %s, which is not a plain file", h.Name)
		case path.IsAbs(name) || path.Clean(name) != name || strings.Contains(name, "..") || !Owned(name):
			return nil, fmt.Errorf("the export holds %s, which is not a file of the config repository", h.Name)
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("the export holds %s twice", name)
		}
		if total += h.Size; h.Size < 0 || total > MaxBundle {
			return nil, fmt.Errorf("the export is larger than %d MiB unpacked", MaxBundle>>20)
		}
		b, err := io.ReadAll(io.LimitReader(t, h.Size))
		if err != nil {
			return nil, err
		}
		out[name] = b
	}
	if len(out) == 0 {
		return nil, errors.New("the export holds no config files")
	}
	return out, nil
}

// Commit writes files into dir, a git working copy (Write: the export's own files only), and commits those (and the ones Write removed) as ao-export with message. It runs ops/config/commit.sh (script): the
// product starts no git itself (ci/gates/no-host-git.sh). It returns the commit the branch is at, and whether this export made it (false: nothing had changed).
func Commit(ctx context.Context, script, dir string, files map[string][]byte, message string) (commit string, made bool, err error) {
	had, err := Read(dir)
	if err != nil {
		return "", false, err
	}
	if _, err := Write(dir, files); err != nil {
		return "", false, err
	}
	var paths bytes.Buffer // the files written and removed, the only ones the script stages
	for n := range files {
		had[n] = nil
	}
	for n := range had {
		paths.WriteString(n + "\x00")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, script, dir, message)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // as in pkg/skills: a timeout takes the script's children with it
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var o, e bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = &paths, &o, &e
	if err := cmd.Run(); err != nil {
		return "", false, fmt.Errorf("the commit to %s failed: %v: %s", dir, err, strings.TrimSpace(e.String()))
	}
	f := strings.Fields(o.String())
	if len(f) != 2 {
		return "", false, fmt.Errorf("the commit to %s said %q", dir, o.String())
	}
	return f[0], f[1] == "made", nil
}
