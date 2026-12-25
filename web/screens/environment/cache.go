package environment

import (
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/domain/environment"
)

func lines(s []string) string { return strings.Join(s, "\n") }

// cacheLines is what the tab says under the fields of the build cache (PAR-180): the base and the layers, then why there is no newer one.
func cacheLines(s environment.CacheState) []string {
	out := []string{"No base yet: runs start without the cache."}
	if s.Commit != "" {
		out[0] = fmt.Sprintf("Base of commit %.10s, made %s ago, %s. The agents' own layers together: %s.", s.Commit, age(time.Since(s.BuiltAt)), size(s.Bytes), size(s.LayersBytes))
	}
	if s.Failed != "" {
		out = append(out, "The last fill failed: "+s.Failed)
	}
	if s.Note != "" {
		out = append(out, s.Note)
	}
	return out
}

func age(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", max(0, int(d.Minutes())))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

func size(n int64) string {
	if n >= 1e9 {
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	}
	return fmt.Sprintf("%d MB", (n+999999)/1e6)
}
