package diskguard

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// tally is one run's count. It goes on beside the looks for as long as it takes, and what it has seen so far counts.
type tally struct {
	cancel context.CancelFunc
	done   chan struct{}
	last   *result // of the whole count before this one

	mu    sync.Mutex // the two below
	owed  int64      // all that the folders held at the run's start: until it is seen again, any of it may have been deleted
	begun []part
}

// part is a folder being counted or counted: Size is what it held at the start, seen what it holds as far as counted.
type part struct {
	Folder
	seen *atomic.Int64
}

type result struct {
	written int64
	folder  string // where most of it is
}

func newTally(rec record) *tally {
	t := &tally{done: make(chan struct{})}
	for _, f := range slices.Concat(rec.Folders, rec.Outside) {
		t.owed += f.Size
	}
	return t
}

func (t *tally) begin(f Folder) *atomic.Int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := part{f, &atomic.Int64{}}
	t.begun = append(t.begun, p)
	return p.seen
}

// walk counts folders one after another; before is what each held at the run's start.
func (t *tally) walk(ctx context.Context, w *walker, folders []Folder, before func(Folder) int64) {
	for _, f := range folders {
		f.Size = before(f)
		if w.add(ctx, f.Path, t.begin(f)) != nil {
			return // cut short: what it saw counts
		}
	}
}

// read is what the run wrote as far as this count knows, never more than a whole count would say: what is not yet seen counts as deleted.
// A large old workspace that is half counted has so grown by nothing, and neither has a run that freed more than it wrote.
func (t *tally) read() result {
	t.mu.Lock()
	defer t.mu.Unlock()
	grew := map[string]int64{}
	sum := -t.owed
	for _, p := range t.begun {
		n := p.seen.Load()
		sum += n
		grew[p.Name] += max(0, n-p.Size)
	}
	r := result{written: max(0, sum)}
	var most int64
	for name, n := range grew {
		if n > most || n == most && n > 0 && name < r.folder {
			r.folder, most = name, n
		}
	}
	return r
}

func (t *tally) over() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// count starts a count of the run's folders, and of what its container has outside them.
func (g *Guard) count(ctx context.Context, name string, rec record) (*tally, error) {
	w, err := newWalker(g.RunDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	t := newTally(rec)
	t.cancel = cancel
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t.walk(ctx, w, rec.Folders, func(f Folder) int64 { return f.Size })
	}()
	go func() {
		defer wg.Done()
		before := map[string]int64{} // nothing of it at the run's start: it was made with the container
		for _, f := range rec.Outside {
			before[f.Path] = f.Size
		}
		pctx, done := context.WithTimeout(ctx, measureTime)
		volumes, logFile, err := g.Box.Writable(pctx, name)
		done()
		if err != nil {
			g.logf("disk guard: %s: %v", name, err)
			t.mu.Lock()
			defer t.mu.Unlock()
			for _, n := range before { // not counted, so not owed either
				t.owed -= n
			}
			return
		}
		if logFile != "" {
			t.begin(Folder{Name: "the log of its output", Size: before[logFile]}).Store(w.file(logFile))
		}
		t.walk(ctx, w, volumes, func(f Folder) int64 { return before[f.Path] })
	}()
	go func() {
		wg.Wait()
		close(t.done)
	}()
	return t, nil
}

// drop ends the counts that run: what they count from no longer holds.
func (g *Guard) drop() {
	for _, t := range g.counts {
		t.cancel()
	}
	g.counts = nil
}

// measureRuns sets what each live run has written. A look waits lookWait for the counts, not for the slowest of them.
func (g *Guard) measureRuns(ctx context.Context, runs []*liveRun) {
	ictx, cancel := context.WithTimeout(ctx, measureTime)
	defer cancel()
	var wg sync.WaitGroup
	for _, r := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := g.Box.Inspect(ictx, r.name)
			if err != nil {
				g.logf("disk guard: %s: %v", r.run(), err)
				return
			}
			r.running = st.Exists && st.Status != "exited" && st.Status != "created"
		}()
	}
	wg.Wait()
	counts := map[int64]*tally{}
	for _, r := range runs {
		if !r.running {
			continue
		}
		rec, err := read(g.RunDir, r.name)
		if err != nil {
			continue
		}
		r.recorded = true
		t := g.counts[r.id]
		if t == nil || t.over() {
			var last *result
			if t != nil {
				v := t.read()
				last = &v
			}
			if t, err = g.count(ctx, r.name, rec); err != nil {
				g.logf("disk guard: %s: %v", r.run(), err)
				r.recorded = false
				continue
			}
			t.last = last
		}
		counts[r.id] = t
		delete(g.counts, r.id)
	}
	g.drop() // of the runs that are gone
	g.counts = counts
	wait := time.After(lookWait)
wait:
	for _, t := range counts {
		select {
		case <-t.done:
		case <-wait:
			break wait
		}
	}
	for _, r := range runs {
		t := counts[r.id]
		if t == nil {
			continue
		}
		v := t.read()
		r.counted = t.over() || t.last != nil
		if !t.over() && t.last != nil && t.last.written > v.written {
			v = *t.last
		}
		r.written, r.folder = v.written, v.folder
	}
}
