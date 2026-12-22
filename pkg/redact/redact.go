// Package redact removes the secret values a run was given from text, by value. A pattern would miss a key of an unknown shape and mask text that only looks like one; the values of one
// run are known (the broker hands them out), so they are the rule. The harness's glue does the same inside the container with jq (harness/lib/common.sh, `redact_filter`): one rule, two
// short implementations, because the two contexts share no runtime. Used by the broker (POST /redact), the scrub (`ao admin scrub`) and its tests.
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Mask is what a value becomes.
const Mask = "[redacted]"

// MinLen: a value shorter than this is a placeholder or a setting ("none"), not a secret, and would mask ordinary words.
const MinLen = 8

// fileMax is the largest file Tree and File will rewrite; a bigger one is reported as an error, never skipped silently.
const fileMax = 512 << 20

// Set is the values to remove. The zero value and nil remove nothing.
type Set struct{ forms [][]byte }

// New makes a set. Each value is removed in every form in which a run can write it (Forms); the longer first, so a value that contains another leaves no tail.
func New(values ...string) *Set {
	seen := map[string]bool{}
	s := &Set{}
	for _, v := range values {
		for _, f := range Forms(v) {
			if !seen[f] {
				seen[f] = true
				s.forms = append(s.forms, []byte(f))
			}
		}
	}
	sort.Slice(s.forms, func(i, j int) bool { return len(s.forms[i]) > len(s.forms[j]) })
	return s
}

// Forms are the texts one value is removed as, each at least MinLen long (a value under MinLen has none). The value as it is, without a final newline (a file is often written with
// one), and each line of a multi-line value (a PEM key, a .netrc): a line-wise writer (the harness's filter, a log) never has the whole value in one piece. Each of these also as JSON writes
// it inside a string (with and without Go's escaping of < > &), percent-encoded (every byte but A-Z a-z 0-9 - _ . ~, as jq's @uri), and in base64 (standard alphabet) as it reads when the value starts a base64 text or a 3-byte
// boundary of one: the full groups only, so the form matches whatever follows. A value that starts at another offset of a base64 text encodes to other characters and is NOT found
// (the known limit of masking by value; the URL-safe alphabet is not tried either). harness/lib/common.sh redact_filter makes the same forms.
func Forms(v string) []string {
	if len(v) < MinLen {
		return nil
	}
	base := []string{v, strings.TrimSuffix(v, "\n")}
	if strings.Contains(v, "\n") {
		for _, l := range strings.Split(v, "\n") {
			base = append(base, strings.TrimRight(l, "\r"))
		}
	}
	var out []string
	add := func(f string) {
		if len(f) >= MinLen {
			out = append(out, f)
		}
	}
	for _, b := range base {
		if len(b) < MinLen {
			continue
		}
		add(b)
		for _, html := range []bool{false, true} { // JSON as jq and most writers write it, and as Go's json.Marshal does (< > & as \u003c \u003e \u0026)
			var j bytes.Buffer
			e := json.NewEncoder(&j)
			e.SetEscapeHTML(html)
			if e.Encode(b) == nil {
				if t := bytes.TrimSpace(j.Bytes()); len(t) >= 2 {
					add(string(t[1 : len(t)-1]))
				}
			}
		}
		add(uriEscape(b))
		add(base64.StdEncoding.EncodeToString([]byte(b))[:len(b)/3*4])
	}
	return out
}

// uriEscape percent-encodes every byte that is not unreserved (RFC 3986 2.3), upper-case hex: what jq's @uri writes, and what url.QueryEscape writes for every value without a space.
func uriEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Empty says there is nothing to remove.
func (s *Set) Empty() bool { return s == nil || len(s.forms) == 0 }

// Bytes returns b with every value replaced, and how many were replaced. b itself is not changed.
func (s *Set) Bytes(b []byte) ([]byte, int) {
	if s.Empty() {
		return b, 0
	}
	n := 0
	for _, f := range s.forms {
		if c := bytes.Count(b, f); c > 0 {
			n += c
			b = bytes.ReplaceAll(b, f, []byte(Mask))
		}
	}
	return b, n
}

// String is Bytes for text.
func (s *Set) String(t string) (string, int) {
	o, n := s.Bytes([]byte(t))
	return string(o), n
}

// File rewrites one regular file in place when it holds a value, and returns how many values it removed. A symbolic link, a FIFO or anything else that is not a regular file is an error (an
// agent chose these names: a link to a file outside would be rewritten by whoever runs the scrub). The file keeps its owner and mode; it is replaced by rename, never half written.
func (s *Set) File(path string) (int, error) {
	if s.Empty() {
		return 0, nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, errors.New("not a regular file")
	}
	if fi.Size() > fileMax {
		return 0, errors.New("file too big to redact")
	}
	b := make([]byte, fi.Size())
	if _, err := f.ReadAt(b, 0); err != nil && fi.Size() > 0 {
		return 0, err
	}
	out, n := s.Bytes(b)
	if n == 0 {
		return 0, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".redact-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return 0, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		tmp.Chown(int(st.Uid), int(st.Gid))
	}
	tmp.Chmod(fi.Mode().Perm())
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	return n, os.Rename(tmp.Name(), path)
}

// Tree redacts every regular file under dir (links are not followed and not counted). It returns the files it changed and the values it removed; the first error stops it.
func (s *Set) Tree(dir string) (files, hits int, err error) {
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if !d.Type().IsRegular() {
			return nil
		}
		n, ferr := s.File(p)
		if ferr != nil {
			return ferr
		}
		if n > 0 {
			files++
			hits += n
		}
		return nil
	})
	return files, hits, err
}
