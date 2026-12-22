package launcher

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"agent_orchestrator/pkg/agentfs"
)

// The scratch volume (slice 10): one podman volume per deputy-owner chat is the researcher's /state (its CLI session, its home and its scratch files), mounted in place of a host
// directory. The launcher makes it when a run asks for it, labels it so the janitor can find the ones of this instance, reads whether it holds a session, measures it, and removes it
// (pkg/chat Research owns when).

// ScratchLabel marks a volume as a research scratch volume.
const ScratchLabel = "ao.scratch"

// EnsureScratchVolume makes the volume when it is not there (labelled with this instance), and does nothing when it is.
func (s *Step) EnsureScratchVolume(ctx context.Context, name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("scratch volume %q is not a volume name", name)
	}
	if _, rc, err := s.podRC(ctx, "volume", "exists", name); err != nil {
		return err
	} else if rc == 0 {
		return nil
	}
	if out, err := s.Pod(ctx, "volume", "create", "--label", ScratchLabel+"=1", "--label", "ao.instance="+s.Instance, name); err != nil {
		return fmt.Errorf("podman volume create %s: %v: %s", name, err, out)
	}
	return nil
}

// mountpoint is where the volume's files are on the host.
func (s *Step) mountpoint(ctx context.Context, name string) (string, error) {
	out, err := s.Pod(ctx, "volume", "inspect", "--format", "{{.Mountpoint}}", name)
	if err != nil || out == "" {
		return "", fmt.Errorf("podman volume inspect %s: %v: %s", name, err, out)
	}
	return out, nil
}

// volumeHasSession says whether the volume holds a session id (/state/session): read through agentfs, since the agent wrote it.
func (s *Step) volumeHasSession(ctx context.Context, name string) bool {
	mp, err := s.mountpoint(ctx, name)
	if err != nil {
		return false
	}
	tree, err := agentfs.Open(mp)
	if err != nil {
		return false
	}
	defer tree.Close()
	b, err := tree.ReadFile("session", 4096)
	return err == nil && len(strings.TrimSpace(string(b))) > 0
}

// ScratchBytes is the size of what the volume holds: every file by its own size, a link as itself (never as its target), so a link the agent made out of the volume counts for nothing.
func (s *Step) ScratchBytes(ctx context.Context, name string) (int64, error) {
	mp, err := s.mountpoint(ctx, name)
	if err != nil {
		return 0, err
	}
	var n int64
	err = filepath.WalkDir(mp, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info, ierr := d.Info(); ierr == nil && !d.IsDir() {
			n += info.Size()
		}
		return nil
	})
	return n, err
}

// ScratchVolumes lists the scratch volumes of this instance.
func (s *Step) ScratchVolumes(ctx context.Context) ([]string, error) {
	out, err := s.Pod(ctx, "volume", "ls", "--filter", "label="+ScratchLabel+"=1", "--filter", "label=ao.instance="+s.Instance, "--format", "{{.Name}}")
	if err != nil {
		return nil, fmt.Errorf("podman volume ls: %v: %s", err, out)
	}
	return strings.Fields(out), nil
}

// RemoveScratchVolume removes the volume, with any container that still holds it. A volume that is not there is removed already.
func (s *Step) RemoveScratchVolume(ctx context.Context, name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("scratch volume %q is not a volume name", name)
	}
	if _, rc, err := s.podRC(ctx, "volume", "exists", name); err != nil || rc != 0 {
		return err
	}
	if out, err := s.Pod(ctx, "volume", "rm", "-f", name); err != nil {
		return fmt.Errorf("podman volume rm %s: %v: %s", name, err, out)
	}
	return nil
}
