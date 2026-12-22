package launcher

import (
	"context"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// BuildNet is where an image build lives: the holder container whose network namespace the builder container joins (--network container:<Holder>), the name server that
// resolves the proxy's alias on that network (--dns of the build), and the proxy every request goes through (the HTTP(S)_PROXY build arguments).
type BuildNet struct{ Holder, DNS, Proxy string }

// OpenBuildNetwork gives an image build the wall of a run: its own --internal network with the proxy attached and the declared hosts as its list, checked by CheckHosts against the
// never list: the same openWall as Prepare. A holder container sits on the network and the builder joins its namespace: the builder's own network, and so the network
// of every RUN step inside it, even one that asks for "host" (spike 2026-11-12, design-fn-image.md). The holder has the network's own name, which is what SweepNetworks takes as
// "a container still uses this network", so the janitor never removes a live build's network. It is labelled ao.imagebuild, never ao.instance: the run janitor (Inventory) only
// looks at ao.instance, and would remove a holder as a container with no run. Safe to call again for the same name.
func (w *Walls) OpenBuildNetwork(ctx context.Context, name string, hosts []string, holderImage string) (BuildNet, error) {
	// the proxy's log names a build only by its address: the window of the network is what the build's refusals are attributed by, as for a run
	oct, err := w.openWall(ctx, contract.WakeSpec{Name: name, RunKey: name, Instance: w.Instance}, hosts, "build")
	if err != nil {
		return BuildNet{}, err
	}
	h := name
	ns, err := w.Pod(ctx, "inspect", h, "--format", "{{.NetworkSettings.SandboxKey}}")
	if err != nil {
		if out, err := w.Pod(ctx, "run", "-d", "--name", h, "--network", w.netName(name), "--label", "ao.imagebuild="+w.Instance, "--read-only", "--cap-drop", "ALL",
			"--security-opt", "no-new-privileges", "--user", "65534:65534", holderImage, "sleep", "86400"); err != nil {
			return BuildNet{}, fmt.Errorf("start the build's network holder: %v: %s", err, out)
		}
		if ns, err = w.Pod(ctx, "inspect", h, "--format", "{{.NetworkSettings.SandboxKey}}"); err != nil {
			return BuildNet{}, fmt.Errorf("the build's network holder has no namespace: %v: %s", err, ns)
		}
	}
	if !strings.HasPrefix(ns, "/") {
		return BuildNet{}, fmt.Errorf("the build's network holder has no namespace path (%q)", ns)
	}
	return BuildNet{Holder: h, DNS: fmt.Sprintf("%s.%d.1", w.Net.Base, oct), Proxy: w.proxyURL()}, nil
}

// CloseBuildNetwork removes the holder, then the network and its list, as a run's teardown does. Safe when any of them is already gone. The caller removes the builder first
// (a container that joined the holder's namespace keeps the holder from going).
func (w *Walls) CloseBuildNetwork(ctx context.Context, name string) error {
	if out, err := w.Pod(ctx, "rm", "-f", "-v", "-t", "0", name); err != nil && !strings.Contains(out, "no such") {
		return fmt.Errorf("remove the build's network holder: %v: %s", err, out)
	}
	return w.teardown(ctx, name)
}
