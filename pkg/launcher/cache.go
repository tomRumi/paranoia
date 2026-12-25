package launcher

// A project's shared build cache (PAR-180): a base that Paranoia alone fills, under each run's cache folders as a podman overlay. What the run writes goes to the agent's own
// layer, <workspace>/layers/<base id>/, outside /work and /state; nothing ever writes into the base.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
)

// Base is a published base as a run may use it: Dir/<i> holds what Folders[i] held after the fill.
type Base struct {
	ID      int64
	Dir     string
	Folders []string
}

// CacheMount is one overlay mount: Base read-only underneath, Upper and Work the agent's own.
type CacheMount struct{ Base, Target, Upper, Work string }

// cachePlan is what Prepare decided for one run, kept in the run's directory (no part of it is mounted), so that Start mounts what Prepare laid out.
type cachePlan struct {
	Base   int64        `json:"base,omitempty"`
	Mounts []CacheMount `json:"mounts,omitempty"`
	Off    bool         `json:"off,omitempty"` // a start with the mounts failed: this run goes without
}

const (
	layersDir   = "layers"
	foldersFile = "folders" // in layersDir: the folders under /state that were ever mounted, deleted with the layers when the card is Done
)

func (w *Walls) planFile(name string) string { return filepath.Join(w.Dir(name), "cache.json") }

func (w *Walls) readPlan(name string) (p cachePlan) {
	b, err := readOwn(w.Dir(name), "cache.json")
	if err != nil || json.Unmarshal(b, &p) != nil {
		return cachePlan{}
	}
	return p
}

func (w *Walls) writePlan(name string, p cachePlan) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(w.planFile(name), b, 0o600)
}

// mountCache gives the run the mounts Prepare planned, while their base is there.
func (w *Walls) mountCache(name string, rs *RunSpec) {
	if p := w.readPlan(name); !p.Off && len(p.Mounts) > 0 {
		if _, err := os.Stat(p.Mounts[0].Base); err == nil {
			rs.Cache, rs.CacheBase = p.Mounts, p.Base
		}
	}
}

// cacheFailed: should the mounts be what failed a start, the next try goes without. A cache never stops a run.
func (w *Walls) cacheFailed(name string, rs RunSpec) {
	if len(rs.Cache) > 0 {
		w.writePlan(name, cachePlan{Off: true})
	}
}

// Holders is what the box's containers, in any state, still hold: workspaces (by directory name under the run directory) and bases (by the ao.base label).
type Holders struct {
	Workspaces map[string]bool
	Bases      map[int64]bool
}

// Holders asks podman. Nothing under a held workspace may be deleted: a delete on the host succeeds and silently takes the mount away inside the running container.
func (w *Walls) Holders(ctx context.Context) (h Holders, err error) {
	for range 3 { // a container that goes away between the two calls fails the inspect
		if h, err = w.holdersOnce(ctx); err == nil {
			return h, nil
		}
	}
	return h, err
}

func (w *Walls) holdersOnce(ctx context.Context) (Holders, error) {
	h := Holders{Workspaces: map[string]bool{}, Bases: map[int64]bool{}}
	ids, rc, err := w.podRC(ctx, "ps", "-aq")
	if err != nil || rc != 0 {
		return h, fmt.Errorf("podman ps: exit %d: %v", rc, err)
	}
	if len(strings.Fields(ids)) == 0 {
		return h, nil
	}
	out, rc, err := w.podRC(ctx, append([]string{"inspect", "--format", `{{index .Config.Labels "ao.base"}}|{{range .Mounts}}{{.Source}}|{{end}}`}, strings.Fields(ids)...)...)
	if err != nil || rc != 0 {
		return h, fmt.Errorf("podman inspect: exit %d: %v", rc, err)
	}
	roots := []string{filepath.Clean(w.RunDir)}
	if real, err := filepath.EvalSymlinks(w.RunDir); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "|")
		if id, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			h.Bases[id] = true
		}
		for _, src := range f[1:] {
			for _, root := range roots {
				if rel, ok := strings.CutPrefix(src, root+string(filepath.Separator)); ok {
					first, _, _ := strings.Cut(rel, string(filepath.Separator))
					h.Workspaces[first] = true
				}
			}
		}
	}
	return h, nil
}

// placeCache is Prepare's cache step and returns the base the run starts on (0: none). A cache never stops a run: whatever goes wrong is logged and the run starts without one.
// It is repeated on every launch tick and touches nothing while any container of the workspace exists.
func (w *Walls) placeCache(ctx context.Context, sp contract.WakeSpec) int64 {
	if w.Base == nil {
		return 0
	}
	base, err := w.layCache(ctx, sp)
	if err != nil {
		log.Printf("launcher: %s starts without the build cache: %v", sp.RunKey, err)
		os.Remove(w.planFile(sp.Name))
		return 0
	}
	return base
}

func (w *Walls) layCache(ctx context.Context, sp contract.WakeSpec) (int64, error) {
	plan := w.readPlan(sp.Name)
	if plan.Off || sp.CardUID == "" || sp.ScratchVolume != "" { // a chat and a scratch-volume run have no layer of their own to keep
		return 0, nil
	}
	ws := w.Workspace(sp)
	held, err := w.Holders(ctx)
	if err != nil {
		return 0, err
	}
	if held.Workspaces[filepath.Base(ws)] {
		_, rc, err := w.podRC(ctx, "container", "exists", sp.Name)
		if err == nil && rc == 0 {
			return plan.Base, nil // this run's own container: it is mounted as planned
		}
		return 0, fmt.Errorf("another container of the workspace %s is still there, so its layer is not mounted twice", filepath.Base(ws))
	}
	b, err := w.Base(ctx, sp)
	if err != nil {
		return 0, err
	}
	if b == nil {
		os.Remove(w.planFile(sp.Name))
		return 0, nil
	}
	mounts, err := layMounts(ws, *b)
	if err != nil {
		return 0, err
	}
	return b.ID, w.writePlan(sp.Name, cachePlan{Base: b.ID, Mounts: mounts})
}

// layMounts readies the workspace for base b: the layers of other bases go, each mount point in /state is emptied, and each folder gets its upper and work directory.
func layMounts(ws string, b Base) ([]CacheMount, error) {
	for _, f := range b.Folders {
		if _, why := environment.CacheFolders(f); why != "" {
			return nil, errors.New(why)
		}
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	own := strconv.FormatInt(b.ID, 10)
	if err := root.MkdirAll(filepath.Join(layersDir, own), 0o700); err != nil {
		return nil, err
	}
	old, err := os.ReadDir(filepath.Join(ws, layersDir))
	if err != nil {
		return nil, err
	}
	for _, e := range old {
		if e.IsDir() && e.Name() != own {
			if err := removeAll(root, filepath.Join(layersDir, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	state, err := os.OpenRoot(filepath.Join(ws, "state"))
	if err != nil {
		return nil, err
	}
	defer state.Close()
	named := namedFolders(ws)
	var mounts []CacheMount
	for i, f := range b.Folders {
		rel := strings.TrimPrefix(f, "/state/")
		if !slices.Contains(named, rel) {
			named = append(named, rel)
		}
		if err := emptyDir(state, rel); err != nil {
			return nil, fmt.Errorf("the mount point %s: %w", f, err)
		}
		layer := filepath.Join(layersDir, own, strconv.Itoa(i))
		for _, d := range []string{"upper", "work"} {
			if err := root.MkdirAll(filepath.Join(layer, d), 0o700); err != nil {
				return nil, err
			}
		}
		mounts = append(mounts, CacheMount{Base: filepath.Join(b.Dir, strconv.Itoa(i)), Target: f, Upper: filepath.Join(ws, layer, "upper"), Work: filepath.Join(ws, layer, "work")})
	}
	return mounts, root.WriteFile(filepath.Join(layersDir, foldersFile), []byte(strings.Join(named, "\n")+"\n"), 0o600)
}

func namedFolders(ws string) (out []string) {
	b, err := readOwn(ws, filepath.Join(layersDir, foldersFile))
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// readOwn reads a small file of the launcher's own under a run directory, through agentfs like every file there.
func readOwn(dir, rel string) ([]byte, error) {
	tree, err := agentfs.Open(dir)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	return tree.ReadFile(rel, 64<<10)
}

// emptyDir makes rel under root an empty directory, following no link: a link or a file anywhere on the way is deleted, and so is what an earlier run left inside.
func emptyDir(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	at := ""
	for i, part := range parts {
		at = filepath.Join(at, part)
		fi, err := root.Lstat(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case fi.IsDir() && i < len(parts)-1:
			if fi.Mode().Perm()&0o700 != 0o700 {
				if err := root.Chmod(at, fi.Mode().Perm()|0o700); err != nil {
					return err
				}
			}
			continue
		case fi.IsDir():
			if err := removeAll(root, at); err != nil {
				return err
			}
		default:
			if err := root.Remove(at); err != nil {
				return err
			}
		}
		if err := root.Mkdir(at, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// dropLayers deletes, at Done, the layers of the workspace ws and the folders that were mounted over (their host folder in /state). The caller has seen that no container holds ws.
func dropLayers(ws string, dry bool) (bool, error) {
	if fi, err := os.Lstat(filepath.Join(ws, layersDir)); err != nil || !fi.IsDir() {
		return false, nil
	}
	if dry {
		return true, nil
	}
	if state, err := os.OpenRoot(filepath.Join(ws, "state")); err == nil {
		defer state.Close()
		for _, rel := range namedFolders(ws) {
			if filepath.IsLocal(rel) && realDir(state, rel, false) {
				if err := removeAll(state, rel); err != nil {
					return false, err
				}
			}
		}
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		return false, err
	}
	defer root.Close()
	return true, removeAll(root, layersDir)
}

// Layers walks the agents' layers of the run directory: it deletes those of a base that stale names (nil: none), unless a container holds the workspace, and with measure
// returns the bytes on disk of the layers that stay, by base.
func Layers(runDir string, stale func(base int64) bool, held Holders, measure bool) (map[int64]int64, error) {
	sizes := map[int64]int64{}
	ents, err := os.ReadDir(runDir)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "ws-") {
			continue
		}
		ws := filepath.Join(runDir, e.Name())
		layers, err := os.ReadDir(filepath.Join(ws, layersDir))
		if err != nil {
			continue
		}
		for _, l := range layers {
			id, err := strconv.ParseInt(l.Name(), 10, 64)
			if err != nil || !l.IsDir() {
				continue
			}
			if stale != nil && stale(id) && !held.Workspaces[e.Name()] {
				root, err := os.OpenRoot(ws)
				if err == nil {
					err = removeAll(root, filepath.Join(layersDir, l.Name()))
					root.Close()
				}
				if err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if measure {
				sizes[id] += DiskBytes(filepath.Join(ws, layersDir, l.Name()))
			}
		}
	}
	return sizes, errors.Join(errs...)
}

// DiskBytes is what the files under dir take on disk. No link is followed; what cannot be read (overlay's own work directory) counts nothing.
func DiskBytes(dir string) (n int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				n += st.Blocks * 512
			}
		}
		return nil
	})
	return n
}

// RemoveTree deletes <parent>/name, read-only directories included, following no link.
func RemoveTree(parent, name string) error {
	root, err := os.OpenRoot(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return removeAll(root, name)
}
