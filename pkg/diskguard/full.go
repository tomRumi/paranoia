package diskguard

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/runlimit"
)

// marker is in every disk alert text of the guard: below the line it tells them from the plain one.
const marker = "wrote as much as is still free"

// Part is one thing that takes space on the full disk.
type Part struct {
	Name string
	Size int64
}

// RunDirParts measures what the run folder holds: the runs' folders, the trash and the build caches (buildsDir is their folder's name).
func RunDirParts(runDir, buildsDir string, volumes func(context.Context) []string) func(context.Context) []Part {
	return func(ctx context.Context) []Part {
		ctx, cancel := context.WithTimeout(ctx, measureTime)
		defer cancel()
		w, err := newWalker(runDir)
		if err != nil {
			return nil
		}
		trash, _ := w.tree(ctx, filepath.Join(runDir, "trash"))
		builds, _ := w.tree(ctx, filepath.Join(runDir, buildsDir))
		var runs, scratch int64
		ents, _ := os.ReadDir(runDir)
		for _, e := range ents {
			if e.IsDir() && e.Name() != "trash" && e.Name() != buildsDir {
				n, _ := w.tree(ctx, filepath.Join(runDir, e.Name()))
				runs += n
			}
		}
		if volumes != nil {
			for _, p := range volumes(ctx) {
				n, _ := w.tree(ctx, p)
				scratch += n
			}
		}
		return []Part{{"run folders", runs}, {"trash", trash}, {"build caches", builds}, {"research volumes", scratch}}
	}
}

func fullText(d Disk, line int, parts []Part, unguarded, counting []string, ended bool) string {
	slices.SortStableFunc(parts, func(a, b Part) int { return cmp.Compare(b.Size, a.Size) })
	var named []string
	rest := d.Used
	for _, p := range parts {
		if p.Size > 0 {
			named = append(named, p.Name+" "+runlimit.Bytes(p.Size))
			rest -= p.Size
		}
	}
	why := "No running run " + marker + ", so none was ended."
	if ended {
		why = "A run that filled it was ended. No other running run " + marker + "."
	}
	text := fmt.Sprintf("The disk is %d%% full. New runs are refused at %d%%. %s", d.Percent, line, why)
	if len(named) > 0 {
		text += " Largest: " + strings.Join(named, ", ") + "."
	}
	text += " " + runlimit.Bytes(max(0, rest)) + " is not explained by these."
	if len(counting) > 0 {
		text += " Still being counted, because they hold very many files: " + strings.Join(counting, ", ") + "."
	}
	if len(unguarded) > 0 {
		text += " Not guarded, because the start of the count is missing: " + strings.Join(unguarded, ", ") + "."
	}
	return text
}

// tell says in the disk alert what takes the space, when no run is ended for it. The parts are measured beside the look: the guard does not wait for that walk.
func (g *Guard) tell(ctx context.Context, d Disk, line int, unguarded, counting []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy || time.Since(g.partAt) < partsEvery {
		return
	}
	g.busy, g.partAt = true, time.Now()
	closed := g.closed
	g.tells.Add(1)
	go func() {
		defer g.tells.Done()
		var parts []Part
		if g.Parts != nil {
			parts = g.Parts(ctx)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.busy = false
		if closed != g.closed {
			return
		}
		var ended bool
		err := g.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.alerts WHERE key LIKE 'disk.run:%' AND resolved_at IS NULL)`).Scan(&ended)
		if err == nil {
			err = (ops.Store{DB: g.DB}).RaiseAt(ctx, "ready.disk", fullText(d, line, parts, unguarded, counting, ended), "readiness", time.Now())
		}
		if err != nil {
			g.partAt = time.Time{}
			g.logf("disk guard: the disk alert: %v", err)
		}
	}()
}

// below puts the plain disk text back (the alert closes further down) and closes the alerts of the runs that were ended.
func (g *Guard) below(ctx context.Context, d Disk, line int) error {
	g.drop()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.partAt = time.Time{}
	g.closed++
	if g.tidy {
		return nil
	}
	plain := fmt.Sprintf("The disk is %d%% full. New runs are refused at %d%%.", d.Percent, line)
	if _, err := g.DB.Exec(ctx, `UPDATE ao.alerts SET text=$1 WHERE key='ready.disk' AND resolved_at IS NULL AND strpos(text, $2) > 0`, plain, marker); err != nil {
		return err
	}
	rows, err := g.DB.Query(ctx, `SELECT key, opened_at < now() - make_interval(secs => $1) FROM ao.alerts WHERE key LIKE 'disk.run:%' AND resolved_at IS NULL`, keepAlert.Seconds())
	if err != nil {
		return err
	}
	var old []string
	young := 0
	for rows.Next() {
		var key string
		var due bool
		if err := rows.Scan(&key, &due); err != nil {
			rows.Close()
			return err
		}
		if due && !g.stuckAlert(key) {
			old = append(old, key)
		} else {
			young++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range old {
		if err := (ops.Store{DB: g.DB}).Resolve(ctx, key); err != nil {
			return err
		}
	}
	g.tidy = young == 0
	return nil
}

// stuckAlert: the alert of a run that could not be stopped stays open, the owner has to act.
func (g *Guard) stuckAlert(key string) bool {
	for id, s := range g.stops {
		if s.stuck && alertKey(id) == key {
			return true
		}
	}
	return false
}
