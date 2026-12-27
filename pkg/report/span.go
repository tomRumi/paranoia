package report

import (
	"slices"
	"time"
)

type span struct{ from, to time.Time }

// spans is a set of moments. merge, minus and and return it sorted and without overlaps.
type spans []span

func (s spans) merge() spans {
	v := slices.Clone(s)
	slices.SortFunc(v, func(a, b span) int { return a.from.Compare(b.from) })
	var out spans
	for _, x := range v {
		if !x.to.After(x.from) {
			continue
		}
		if n := len(out); n > 0 && !x.from.After(out[n-1].to) {
			if x.to.After(out[n-1].to) {
				out[n-1].to = x.to
			}
			continue
		}
		out = append(out, x)
	}
	return out
}

func (s spans) minus(o spans) spans {
	o = o.merge()
	var out spans
	for _, x := range s.merge() {
		at := x.from
		for _, y := range o {
			if !y.to.After(at) || !y.from.Before(x.to) {
				continue
			}
			if y.from.After(at) {
				out = append(out, span{at, y.from})
			}
			at = y.to
		}
		if x.to.After(at) {
			out = append(out, span{at, x.to})
		}
	}
	return out
}

func (s spans) and(o spans) spans { return s.minus(s.minus(o)) }
