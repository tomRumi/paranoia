package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/seccomp"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
)

// newReadiness is design 10.1 for the walled launcher: the host-side check with its probes wired to the real things, and the harness's `ready` verb in a container of its own.
// Each probe asks the thing itself; none is skipped (a probe that is not wired is a configuration problem, by design of pkg/ready).
func newReadiness(pool *pgxpool.Pool, w *launcher.Walls, runDir string) ready.Readiness {
	op, _ := w.Broker.(*broker.Opener)
	return ready.Readiness{Container: w, Host: &ready.Host{DB: pool, RunDir: runDir, P: ready.Probes{
		DiskUsedPercent: diskUsedPercent,
		VaultUnsealed:   vaultUnsealed,
		SquidUp:         w.ProxyUp,
		MemoryUp:        memoryUp,
		BrokerUp:        op.Up,
		ImagePresent:    w.ImagePresent,
		SecretExists:    op.SecretExists,
		TreeHash:        seed.TreeSHA256,
		SkillsMissing:   skillsMissing(pool),
		BrowserProfile:  func(context.Context) error { return seccomp.CheckBrowserSeccomp(seccomp.DefaultSeccomp, w.Seccomp) },
	}}}
}

// statusProbes are the readiness probes the status page asks. memoryUp answers "fine" when no memory service is configured (a run of such an instance needs none), which on a status
// page would be a green without a reading: there the probe is left out, and the page says "not configured".
func statusProbes(rd ready.Readiness) ready.Probes {
	p := rd.Host.P
	if os.Getenv("AO_MEMORY_URL") == "" {
		p.MemoryUp = nil
	}
	return p
}

// skillsMissing is readiness's skills probe (nil when this instance has no skills store): the one resolver the launcher places a run's skills with (SkillSources.Missing,
// the same service skillMounts calls Resolve on), so a skill of any registered source is found, or refused naming its source, in the same words.
func skillsMissing(pool *pgxpool.Pool) func(context.Context, []string, []string) ([]string, error) {
	st := skillStore()
	if st == nil {
		return nil
	}
	return skillSourceService(store.UnitOfWork{DB: pool}, st, nil, nil).MissingAll
}

func diskUsedPercent(path string) (int, error) {
	used, total, err := diskUsage(path)
	if err != nil {
		return 0, err
	}
	return usedPercent(used, total), nil
}

// diskUsage is the used and the whole size in bytes of the disk that holds path.
func diskUsage(path string) (used, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	if st.Blocks == 0 {
		return 0, 0, fmt.Errorf("%s reports no blocks", path)
	}
	return (st.Blocks - st.Bavail) * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}

// usedPercent is rounded down, for the alert and the clean-up alike.
func usedPercent(used, total uint64) int { return int(100 * used / total) }

// vaultUnsealed asks OpenBao's own unauthenticated health endpoint (GET /v1/sys/health: 200 active, 429 standby, 503 sealed): the app holds no vault identity and needs none for this.
func vaultUnsealed(ctx context.Context) error {
	return httpUp(ctx, envOr("AO_BAO_ADDR", "http://127.0.0.1:8200")+"/v1/sys/health", func(code int) bool { return code == 200 || code == 429 })
}

// memoryUp asks the memory service (AO_MEMORY_URL, its address) at /healthz, which hms answers `ok` without a token, naming nothing (internal/server/server.go Handler). An instance with no address configured has no
// memory to ask; a run of such an instance has no memory binding either, and readiness says that in words (pkg/ready memory_binding_missing).
func memoryUp(ctx context.Context) error {
	u := os.Getenv("AO_MEMORY_URL")
	if u == "" {
		return nil
	}
	return httpUp(ctx, strings.TrimRight(u, "/")+"/healthz", func(code int) bool { return code == 200 })
}

func httpUp(ctx context.Context, url string, ok func(int) bool) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if !ok(resp.StatusCode) {
		return fmt.Errorf("answered HTTP %d", resp.StatusCode)
	}
	return nil
}
