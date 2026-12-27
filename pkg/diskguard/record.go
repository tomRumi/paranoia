package diskguard

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/launcher"
)

// recordFile is in the run's own directory, of which only sub-folders are mounted: the run cannot write it.
const recordFile = "disk-start.json"

// Folder is one place a run writes to, with what it held when the run started. Name is what a person is told.
type Folder struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type record struct {
	Folders []Folder `json:"folders"`
	Outside []Folder `json:"outside,omitempty"` // image volumes and the log, at a count taken again
}

// Folders are the places the run of sp can write to. The last ones hold the others and catch what is beside them.
func Folders(ctx context.Context, s *launcher.Step, sp contract.WakeSpec) ([]Folder, error) {
	d, ws := s.Dir(sp.Name), s.Workspace(sp)
	state := filepath.Join(ws, "state")
	if sp.ScratchVolume != "" {
		mp, err := s.Mountpoint(ctx, sp.ScratchVolume)
		if err != nil {
			return nil, err
		}
		state = mp
	}
	return []Folder{{Path: filepath.Join(ws, "work"), Name: "/work"}, {Path: state, Name: "/state"}, {Path: filepath.Join(d, "outbox"), Name: "/outbox"},
		{Path: filepath.Join(d, "skills-new"), Name: "/skills-new"}, {Path: filepath.Join(ws, "layers"), Name: "its build cache folders"},
		{Path: ws, Name: "its run folder"}, {Path: d, Name: "its run folder"}}, nil
}

func measure(ctx context.Context, w *walker, folders []Folder) ([]Folder, error) {
	out := append([]Folder(nil), folders...)
	for i := range out {
		n, err := w.tree(ctx, out[i].Path)
		if err != nil {
			return out, err
		}
		out[i].Size = n
	}
	return out, nil
}

// Start records what the folders of the run name hold before its first container. A second call changes nothing: the count is from the run's own start.
func Start(ctx context.Context, runDir, name string, folders []Folder) error {
	if _, err := os.Lstat(filepath.Join(runDir, name, recordFile)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	w, err := newWalker(runDir)
	if err != nil {
		return err
	}
	now, err := measure(ctx, w, folders)
	if err != nil {
		return err
	}
	return save(runDir, name, record{Folders: now})
}

// save stores where the run's count starts.
func save(runDir, name string, rec record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f := filepath.Join(runDir, name, recordFile)
	if err := os.WriteFile(f+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(f+".tmp", f)
}

func read(runDir, name string) (r record, err error) {
	b, err := os.ReadFile(filepath.Join(runDir, name, recordFile))
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}
