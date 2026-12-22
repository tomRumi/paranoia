package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
)

// fakeBuildPodman is fakeNetPodman plus the holder container: `run -d` records its argv, `inspect` answers its namespace path, `rm` records the removal.
func fakeBuildPodman(t *testing.T) (stub, dir string) {
	dir = t.TempDir()
	stub = filepath.Join(dir, "podman")
	script := `#!/bin/sh
d=` + dir + `
echo "$*" >> $d/calls
case "$1 $2" in
"network inspect") case "$*" in *Created*) echo 0; exit 0;; esac; [ -f $d/net ] && cat $d/net && exit 0; exit 1;;
"network create") for a in "$@"; do case "$prev" in --subnet) echo "$a" > $d/net;; esac; prev=$a; done; echo "$a" > $d/netname; exit 0;;
"network ls") case "$*" in *Subnets*) cat $d/net 2>/dev/null;; *) cat $d/netname 2>/dev/null;; esac; exit 0;;
"network connect"|"network disconnect") exit 0;;
"network rm") [ -f $d/holder ] && { echo "network is in use"; exit 2; }; rm -f $d/net $d/netname; exit 0;;
"container exists") [ -f $d/holder ] && grep -q -- "--name $3 " $d/holder && exit 0; exit 1;;
"run -d") echo "$* " > $d/holder; echo cid; exit 0;;
"inspect "*) [ -f $d/holder ] && echo /run/user/1/netns/netns-x && exit 0; exit 1;;
"rm -f") rm -f $d/holder; exit 0;;
esac
echo "unexpected: $*"; exit 3
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stub, dir
}

func buildWalls(stub, dir string, never ...string) *Walls {
	return &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(dir, "runs"), Instance: "t"},
		Net:   NetConfig{Base: "10.90", First: 7, Last: 7, Squid: "ao-squid", ListsDir: dir},
		Never: func(context.Context) ([]string, error) { return never, nil }}
}

// A build gets the wall of a run: its own internal network with the proxy on it and the declared hosts as its list, and a holder whose network namespace the builder joins. The holder carries no ao.instance label, so the run janitor never takes it for a lost run.
func TestABuildNetworkIsARunsWallWithAHolder(t *testing.T) {
	stub, dir := fakeBuildPodman(t)
	w := buildWalls(stub, dir)
	var recorded string
	w.Network = func(_ context.Context, sp contract.WakeSpec, oct int, net string) error {
		recorded = fmt.Sprintf("%s %d %s", sp.RunKey, oct, net)
		return nil
	}
	ctx := context.Background()
	bn, err := w.OpenBuildNetwork(ctx, "t-imgbuild-4", []string{"deb.example.org", "registry.example.net"}, "alpine@sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	if bn.Holder != "t-imgbuild-4" || bn.DNS != "10.90.7.1" || bn.Proxy != "http://egress:3128" {
		t.Fatalf("build net %+v", bn)
	}
	if recorded != "t-imgbuild-4 7 aonet-t-imgbuild-4" { // the proxy log's refusals reach the build only through this window (box 2026-11-13: none did)
		t.Fatalf("the build's network was recorded as %q", recorded)
	}
	list, _ := os.ReadFile(filepath.Join(dir, "10.90.7.list"))
	if string(list) != "deb.example.org\nregistry.example.net\n" {
		t.Fatalf("list %q", list)
	}
	holder, _ := os.ReadFile(filepath.Join(dir, "holder"))
	for _, want := range []string{"--network aonet-t-imgbuild-4", "--cap-drop ALL", "--read-only", "alpine@sha256:abc"} {
		if !strings.Contains(string(holder), want) {
			t.Fatalf("holder argv lacks %q: %s", want, holder)
		}
	}
	if strings.Contains(string(holder), "ao.instance") {
		t.Fatalf("the holder must not look like a run to the janitor: %s", holder)
	}
	if err := w.CloseBuildNetwork(ctx, "t-imgbuild-4"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"holder", "net", "10.90.7.list"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("%s left after close", f)
		}
	}
}

// A host on the never list is refused before anything exists: the same one rule (CheckHosts) as a run's list.
func TestABuildNeverReachesANeverHost(t *testing.T) {
	stub, dir := fakeBuildPodman(t)
	w := buildWalls(stub, dir, "site.example.com")
	if _, err := w.OpenBuildNetwork(context.Background(), "t-imgbuild-5", []string{"SITE.example.com."}, "alpine@sha256:abc"); err == nil || !strings.Contains(err.Error(), "on no list") {
		t.Fatalf("never host: %v", err)
	}
	if calls, _ := os.ReadFile(filepath.Join(dir, "calls")); len(calls) != 0 {
		t.Fatalf("podman was called: %s", calls)
	}
}

// M4: the janitor's network sweep must see a live build's network as used. It frees a network whose container of the same name does not exist, so the holder has that name;
// and a network it cannot remove does not stop it sweeping the rest.
func TestTheSweepLeavesALiveBuildNetwork(t *testing.T) {
	stub, dir := fakeBuildPodman(t)
	w := buildWalls(stub, dir)
	ctx := context.Background()
	if _, err := w.OpenBuildNetwork(ctx, "t-imgbuild-6", []string{"deb.example.org"}, "alpine@sha256:abc"); err != nil {
		t.Fatal(err)
	}
	gone, err := w.SweepNetworks(ctx, 0, false)
	if err != nil || len(gone) != 0 {
		t.Fatalf("the sweep took a live build's network: %v %v", gone, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "net")); err != nil {
		t.Fatal("the build's network is gone")
	}
}

// Runs, builds and the env editor share one never rule (ready.NeverHit): a leading-dot entry that covers a never host, and a host under a never domain, are refused here
// too, not only the exact name.
func TestCheckHostsRefusesWhatCoversOrSitsUnderANeverHost(t *testing.T) {
	never := []string{"shop.example.org", ".secret.test"}
	for _, h := range []string{"shop.example.org", ".example.org", "a.secret.test"} {
		if err := CheckHosts([]string{"api.ok.test", h}, never); err == nil {
			t.Errorf("CheckHosts let %s through", h)
		}
	}
	if err := CheckHosts([]string{"api.ok.test", "example.org"}, never); err != nil {
		t.Errorf("a neighbour host refused: %v", err)
	}
}

// The wall's check refuses the open-egress entry as it refuses any non-name, so an image build's recipe (or any caller that names a list) cannot carry it: only the run path writes it, after
// the check (Walls.Open).
func TestCheckHostsRefusesTheOpenEgressEntry(t *testing.T) {
	for _, h := range []string{environment.OpenEgress, "**", "*.ok.test", "a*"} {
		if err := CheckHosts([]string{"api.ok.test", h}, []string{"real.test"}); err == nil {
			t.Errorf("%q passed the wall's check", h)
		}
	}
}
