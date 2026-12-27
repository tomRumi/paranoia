package diskguard

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A count that takes longer than a look (PAR-30).

// slow: the first count of these containers does not finish.
type slow struct {
	*rbox
	of    map[string]bool
	asked *sync.Map
}

func (s slow) Writable(ctx context.Context, n string) ([]Folder, string, error) {
	if _, again := s.asked.LoadOrStore(n, true); s.of[n] && !again {
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	return s.rbox.Writable(ctx, n)
}

func TestWhatACountHasSeenSoFarEndsTheFiller(t *testing.T) {
	for _, stuck := range [][]string{{"filler"}, {"other"}, {"filler", "other"}} {
		r := newRig(t)
		of := map[string]bool{}
		for _, n := range stuck {
			of[n] = true
		}
		r.g.Box = slow{r.box, of, &sync.Map{}}
		t.Cleanup(r.g.drop)
		put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
		at := time.Now()
		r.look(t, 1)
		if r.box.stops["filler"] != 1 || r.box.stops["other"] != 0 || time.Since(at) > 3*lookWait {
			t.Fatalf("count of %v not finished: %v after %s", stuck, r.box.stops, time.Since(at))
		}
	}
}

// A run whose count is not finished is named in the disk alert, and the next look reads the same count on.
func TestTheDiskAlertNamesARunStillBeingCounted(t *testing.T) {
	r := newRig(t)
	r.g.Box = slow{r.box, map[string]bool{"filler": true}, &sync.Map{}}
	t.Cleanup(r.g.drop)
	r.look(t, 1)
	r.g.tells.Wait()
	var text string
	if err := r.pool.QueryRow(context.Background(), `SELECT text FROM ao.alerts WHERE key='ready.disk'`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Still being counted, because they hold very many files: R-1.") {
		t.Fatal(text)
	}
	put(t, filepath.Join(r.dir, "other", "work", "f"), 10<<10)
	r.look(t, 1)
	if r.box.stops["other"] != 1 || r.box.stops["filler"] != 0 {
		t.Fatalf("%v", r.box.stops)
	}
}

// What is not yet seen may be deleted: a count that is not finished never reads more than a whole one.
func TestAHalfCountedFolder(t *testing.T) {
	c := newTally(record{Folders: []Folder{{Size: 100}, {Size: 1000}}})
	c.begin(Folder{Name: "/work", Size: 100}).Store(400)
	state := c.begin(Folder{Name: "/state", Size: 1000})
	for _, x := range []struct{ seen, written int64 }{{0, 0}, {700, 0}, {750, 50}, {1000, 300}} {
		state.Store(x.seen)
		if got := c.read(); got.written != x.written {
			t.Fatalf("%d seen of /state: %+v", x.seen, got)
		}
	}
	if got := c.read(); got.folder != "/work" {
		t.Fatalf("%+v", got)
	}
}

// The same in a look: a volume that held 20 MB is not counted yet, so 10 MB in /work may still be less than was freed there.
func TestARunThatMayHaveFreedMoreThanItWroteIsNotEnded(t *testing.T) {
	r := newRig(t)
	rec, err := read(r.dir, "filler")
	if err != nil {
		t.Fatal(err)
	}
	rec.Outside = []Folder{{Path: filepath.Join(r.dir, "vol"), Name: "the volume at /data", Size: 20 << 20}}
	if err := save(r.dir, "filler", rec); err != nil {
		t.Fatal(err)
	}
	r.g.Box = slow{r.box, map[string]bool{"filler": true}, &sync.Map{}}
	t.Cleanup(r.g.drop)
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	r.look(t, 1)
	if r.box.stops["filler"] != 0 {
		t.Fatalf("%v", r.box.stops)
	}
}

// A file that is moved while the count runs is reached twice and counts once.
func TestAMovedFileCountsOnce(t *testing.T) {
	run := t.TempDir()
	put(t, filepath.Join(run, "a", "big"), 4096)
	put(t, filepath.Join(run, "b", "small"), 1)
	w, err := newWalker(run)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := w.tree(context.Background(), filepath.Join(run, "a"))
	if err := os.Rename(filepath.Join(run, "a", "big"), filepath.Join(run, "b", "big")); err != nil {
		t.Fatal(err)
	}
	if then, _ := w.tree(context.Background(), filepath.Join(run, "b")); first < 4<<20 || then >= 1<<20 {
		t.Fatalf("%d, then %d", first, then)
	}
}

// stand: what of the container lies outside is answered by of, which sees the how-manyeth question for this container it is.
type stand struct {
	*rbox
	mu    *sync.Mutex
	asked map[string]int
	of    func(ctx context.Context, name string, nth int) ([]Folder, error)
}

func (s stand) Writable(ctx context.Context, n string) ([]Folder, string, error) {
	s.mu.Lock()
	s.asked[n]++
	nth := s.asked[n]
	s.mu.Unlock()
	v, err := s.of(ctx, n, nth)
	return v, "", err
}

func hang(ctx context.Context) ([]Folder, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (r *rig) stand(t *testing.T, of func(context.Context, string, int) ([]Folder, error)) []Folder {
	r.g.Box = stand{r.box, &sync.Mutex{}, map[string]int{}, of}
	t.Cleanup(r.g.drop)
	put(t, filepath.Join(r.dir, "vol", "f"), 10<<10)
	return []Folder{{Path: filepath.Join(r.dir, "vol"), Name: "the volume at /data"}}
}

// A count longer than a look goes on: started anew at each look it would never end.
func TestACountLongerThanALookGoesOn(t *testing.T) {
	r := newRig(t)
	var vol []Folder
	vol = r.stand(t, func(ctx context.Context, n string, _ int) ([]Folder, error) {
		if n != "filler" {
			return nil, nil
		}
		select {
		case <-time.After(lookWait * 5 / 2):
			return slices.Clone(vol), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	r.look(t, 4)
	if r.box.stops["filler"] != 1 {
		t.Fatalf("%v", r.box.stops)
	}
}

// The last whole count stands while the next one runs.
func TestTheLastWholeCountStandsWhileTheNextRuns(t *testing.T) {
	r := newRig(t)
	var vol []Folder
	vol = r.stand(t, func(ctx context.Context, n string, nth int) ([]Folder, error) {
		if n != "filler" {
			return nil, nil
		}
		if nth == 1 {
			return slices.Clone(vol), nil
		}
		return hang(ctx)
	})
	r.d.Free = 50 << 20
	r.look(t, 1)
	r.d.Free = 5 << 20
	r.look(t, 1)
	if r.box.stops["filler"] != 1 {
		t.Fatalf("%v", r.box.stops)
	}
}

// A count that was running when a run was ended counts from the record before: it is not read on.
func TestARunningCountIsDroppedAtAStop(t *testing.T) {
	r := newRig(t)
	r.stand(t, func(ctx context.Context, n string, nth int) ([]Folder, error) {
		if n == "other" && nth == 1 {
			return hang(ctx)
		}
		return nil, nil
	})
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	put(t, filepath.Join(r.dir, "other", "work", "f"), 8<<10)
	r.look(t, 3)
	if r.box.stops["filler"] != 1 || r.box.stops["other"] != 0 {
		t.Fatalf("%v", r.box.stops)
	}
}
