package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/settings"
)

// LimitsPage is what the Limits page shows. A setting that cannot be read is said so in its own field and does not stop the page (an unreadable limit must be seen, not hidden).
type LimitsPage struct {
	Paused               bool
	Build                settings.BuildLimits
	BuildProblem         string // "" when the five limits are set and pass the rule
	Never                []string
	NeverUnreadable      bool
	NoProgress, Horizon  int
	NoProgressUnreadable bool
	Rows                 []settings.LimitRow
}

// Limits reads the Limits page. An error is a failed read of the paused row, which the page cannot say anything without.
func (s *Service) Limits(ctx context.Context) (LimitsPage, error) {
	rd := s.UoW.Read().Settings()
	var p LimitsPage
	var err error
	if p.Paused, err = config.Get(ctx, rd, config.Paused); err != nil {
		return p, err
	}
	p.Build, err = readBuild(ctx, rd)
	if err != nil {
		p.BuildProblem = err.Error()
	}
	var nerr error
	if p.Never, nerr = config.Must(ctx, rd, config.EgressNeverHosts); nerr != nil {
		p.NeverUnreadable = true
	}
	n, e1 := config.Must(ctx, rd, config.NoProgressMin)
	h, e2 := config.Must(ctx, rd, config.RunHorizonHours)
	p.NoProgress, p.Horizon, p.NoProgressUnreadable = n, h, e1 != nil || e2 != nil || n < 1 || h < 1
	p.Rows = make([]settings.LimitRow, len(settings.LimitRows))
	copy(p.Rows, settings.LimitRows)
	for i := range p.Rows {
		p.Rows[i].Value = p.Rows[i].Default
		raw, ok, err := rd.Lookup(ctx, p.Rows[i].Key)
		if err != nil || !ok {
			continue
		}
		if p.Rows[i].Max == 0 {
			var l []string
			json.Unmarshal(raw, &l)
			p.Rows[i].Value = strings.Join(l, "\n")
		} else {
			p.Rows[i].Value = strings.Trim(string(raw), `"`)
		}
	}
	return p, nil
}

func readBuild(ctx context.Context, rd settings.Repo) (settings.BuildLimits, error) {
	var l settings.BuildLimits
	var err error
	if l.Minutes, err = config.Must(ctx, rd, config.ImageBuildMin); err == nil {
		if l.Memory, err = config.Must(ctx, rd, config.ImageBuildMemory); err == nil {
			if l.CPUs, err = config.Must(ctx, rd, config.ImageBuildCPUs); err == nil {
				if l.Pids, err = config.Must(ctx, rd, config.ImageBuildPids); err == nil {
					l.DiskGiB, err = config.Must(ctx, rd, config.ImageBuildDisk)
				}
			}
		}
	}
	if err != nil {
		return settings.BuildLimits{}, fmt.Errorf("the build limits on the Limits page are not set or not readable: %w", err)
	}
	return l, l.Check()
}
