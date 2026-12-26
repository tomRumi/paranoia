package main

import (
	"context"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/launcher"
	lfakes "agent_orchestrator/pkg/launcher/fakes"
	"agent_orchestrator/pkg/ready"
)

// newLauncher is the real podman launcher of the driver: the slice-1 step runner by default, and with LAUNCHER=walls the M2.1 launcher (own --internal network per run,
// the egress proxy, the flags of design 6.2) with the broker's socket per run (M2.2). The test titles still pick what the fake harness does.
func newLauncher(pool *pgxpool.Pool, runDir string) (engine.Launcher, engine.Readiness) {
	step := lfakes.StepRunner{Step: launcher.Step{Podman: os.Getenv("PODMAN"), RunDir: runDir, Instance: os.Getenv("INSTANCE")}, Script: script}
	if os.Getenv("LAUNCHER") != "walls" {
		return &step, nil
	}
	step.Step.Render = step.Files // the walled launcher gives the fake harness its files the way it gives a real one its own
	w := &launcher.Walls{
		Step: step.Step,
		Net:  launcher.NetConfig{Base: "10.91", First: 120, Last: 200, Squid: "aoci-wall-squid", ListsDir: envDefault("WALL_LISTS", "/srv/ao_ci/data/wall/lists")},
		Limits: func(sp contract.WakeSpec) launcher.Limits {
			l := launcher.DefaultLimits
			for _, w := range strings.Fields(sp.CardTitle) { // "mem=128m" in a title sets the memory limit of that card's runs
				if m, ok := strings.CutPrefix(w, "mem="); ok {
					l.Memory = m
				}
				if n, ok := strings.CutPrefix(w, "pids="); ok {
					l.Pids, _ = strconv.Atoi(n)
				}
			}
			return l
		},
		Hosts: func(_ context.Context, sp contract.WakeSpec) ([]string, error) {
			var h []string
			for _, w := range strings.Fields(sp.CardTitle) { // "host=name" in a title puts that name on the run's egress list
				if n, ok := strings.CutPrefix(w, "host="); ok {
					h = append(h, n)
				}
			}
			return h, nil
		},
		SocketRoot: envDefault("SOCKET_ROOT", runDir+"/socks"),
		Broker:     &broker.Opener{Pool: pool, Admin: os.Getenv("ADMIN_SOCK"), SocketWait: envDur("SOCKET_WAIT", 0)},
	}
	return w, ready.Readiness{Container: w} // the harness's own ready verb; the host side is tested at its unit and on the product's wiring (cmd/ao/ready.go)
}

func envDefault(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
