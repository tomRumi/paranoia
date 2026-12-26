package redact

import (
	"bytes"
	"sort"
)

// A harness, the log collector and the app's own bounds cut a text at lengths this package does not know. What they leave of a value is its start, which no whole form matches (PAR-238).

// MinPiece: a shorter start of a value at a cut stays; it would mask ordinary words.
const MinPiece = 6

// cutBefore are the words a harness writes right behind the text it cut (harness/claude/run, a tool's error). endMarks are such words only at the end of a text (pkg/runlog, pkg/runlimit).
const cutBefore = " -- result failed"

var endMarks = [][]byte{[]byte("..."), []byte("…")}

// CutPlaces are the places of b where a text may have been cut: the end of each NUL-joined part (screens join log lines so), before the mark of a cut at that end, and before cutBefore.
func CutPlaces(b []byte) []int {
	var out []int
	for start := 0; ; {
		end := len(b)
		if i := bytes.IndexByte(b[start:], 0); i >= 0 {
			end = start + i
		}
		out = append(out, end)
		for _, m := range endMarks {
			if bytes.HasSuffix(b[start:end], m) {
				out = append(out, end-len(m))
			}
		}
		for at := start; ; {
			i := bytes.Index(b[at:end], []byte(cutBefore))
			if i < 0 {
				break
			}
			out = append(out, at+i)
			at += i + 1
		}
		if end == len(b) {
			return out
		}
		start = end + 1
	}
}

// Partial is the length of the longest tail of data that is a proper prefix of a form.
func (s *Set) Partial(data []byte) int {
	best := 0
	if s == nil {
		return 0
	}
	for _, f := range s.forms {
		for k := min(len(f)-1, len(data)); k > best; k-- {
			if data[len(data)-k] == f[0] && bytes.HasSuffix(data, f[:k]) {
				best = k
				break
			}
		}
	}
	return best
}

// Shown is b as it may be shown or kept: every value replaced, and also a start of a value (MinPiece or more) that stands at a cut. Both are looked for in b as it came and masked
// together: replacing whole values first would destroy the start of a longer one that begins with a shorter one. b is not changed. For answers only, never to rewrite a file (File, Tree).
//
// Known limits: a text that ends in the start of a held value without having been cut there (a connection URL's "https:/", a .netrc's "machine") is masked too, and the broker's answer is
// also stored (a change's file list, the names a harness received, a run check's output), so such a name stays masked. A cut that keeps a value's end instead of its start is not covered.
func (s *Set) Shown(b []byte) []byte {
	if s.Empty() {
		return b
	}
	var spans [][2]int
	for _, f := range s.forms {
		for at := 0; ; {
			i := bytes.Index(b[at:], f)
			if i < 0 {
				break
			}
			spans = append(spans, [2]int{at + i, at + i + len(f)})
			at += i + 1
		}
	}
	for _, p := range CutPlaces(b) {
		if k := s.Partial(b[:p]); k >= MinPiece {
			spans = append(spans, [2]int{p - k, p})
		}
	}
	return Cover(b, spans)
}

// Cover is b with each span [from, to) replaced by Mask, overlapping spans by one.
func Cover(b []byte, spans [][2]int) []byte {
	if len(spans) == 0 {
		return b
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var out []byte
	done := 0
	for _, x := range spans {
		if x[0] >= done {
			out = append(append(out, b[done:x[0]]...), Mask...)
		}
		done = max(done, x[1])
	}
	return append(out, b[done:]...)
}
