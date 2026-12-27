package diskguard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/launcher"
)

// Podman is the Box of the product: the launcher's own inspect and stop, and podman for the rest.
type Podman struct {
	*launcher.Step
}

func (p Podman) Stop(ctx context.Context, name string, grace time.Duration) error {
	return p.Step.Stop(ctx, name, grace)
}

func (p Podman) Kill(ctx context.Context, name string) error {
	if out, err := p.Pod(ctx, "kill", name); err != nil {
		return fmt.Errorf("podman kill %s: %v: %s", name, err, out)
	}
	return nil
}

// Writable reads the container's own record of its mounts. The launcher mounts one named volume (a researcher's /state, counted as a folder of the run): the others are the image's.
func (p Podman) Writable(ctx context.Context, name string) ([]Folder, string, error) {
	out, err := p.Pod(ctx, "inspect", name, "--format", "{{json .}}")
	if err != nil {
		return nil, "", fmt.Errorf("podman inspect %s: %v", name, err)
	}
	return parseWritable(out)
}

func parseWritable(out string) ([]Folder, string, error) {
	var c struct {
		Mounts     []struct{ Type, Name, Source, Destination string }
		LogPath    string
		HostConfig struct{ LogConfig struct{ Path string } }
	}
	// the answer may start with a warning of podman's
	if i := strings.Index(out, "{"); i > 0 {
		out = out[i:]
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		return nil, "", fmt.Errorf("podman inspect: %w", err)
	}
	var volumes []Folder
	for _, m := range c.Mounts {
		if m.Type == "volume" && m.Destination != "/state" && m.Source != "" {
			volumes = append(volumes, Folder{Path: m.Source, Name: "the volume at " + m.Destination})
		}
	}
	log := c.LogPath
	if log == "" {
		log = c.HostConfig.LogConfig.Path
	}
	return volumes, log, nil
}
