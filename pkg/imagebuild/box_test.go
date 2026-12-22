package imagebuild

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/launcher"
)

// Box tests: real podman, rootless, as the user that runs them (at BOX OPEN, as ao_ci; never under ci.lock's suite). They run the build's job (RunJob) on a plain internal
// network with a holder, no proxy: what they prove is the builder's walls, not the proxy's list (that is the run walls' own suite). Set AO_BOX_IMAGEBUILD=1, AO_BUILDER_IMAGE
// (ops/pins.txt IMG_BUILDER) and AO_BOX_BASE (ops/pins.txt IMG_ALPINE).
func boxPlan(t *testing.T, minutes, pids int) (Plan, string) {
	if os.Getenv("AO_BOX_IMAGEBUILD") != "1" {
		t.Skip("box test: set AO_BOX_IMAGEBUILD=1, AO_BUILDER_IMAGE and AO_BOX_BASE")
	}
	base, builder := os.Getenv("AO_BOX_BASE"), os.Getenv("AO_BUILDER_IMAGE")
	name := fmt.Sprintf("aobox-imgbuild-%d", time.Now().UnixNano()%1e9)
	pod := func(args ...string) string {
		out, err := exec.Command("podman", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("podman %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	pod("network", "create", "--internal", name)
	pod("run", "-d", "--name", name, "--network", name, base, "sleep", "3600")
	gw := pod("network", "inspect", name, "--format", "{{range .Subnets}}{{.Gateway}}{{end}}")
	dir := t.TempDir()
	t.Cleanup(func() {
		exec.Command("podman", "rm", "-f", "-v", "-t", "0", "--ignore", name+"-builder", name).Run()
		exec.Command("podman", "network", "rm", name).Run()
		exec.Command("podman", "unshare", "rm", "-rf", filepath.Join(dir, "store"), filepath.Join(dir, "runroot")).Run()
		exec.Command("podman", "rmi", "--ignore", "localhost/aobox-imgbuild:1").Run()
	})
	p := Plan{Podman: "podman", Bases: []string{base}, Builder: builder, Container: name + "-builder", Ref: "localhost/aobox-imgbuild:1",
		Net: launcher.BuildNet{Holder: name, DNS: gw, Proxy: "http://127.0.0.1:9"}, Limits: Limits{Minutes: minutes, Memory: "512m", CPUs: 1, Pids: pids, DiskGiB: 20}}
	os.MkdirAll(filepath.Join(dir, "work", "context"), 0o700)
	if err := p.write(dir); err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func boxRecipe(t *testing.T, dir string, p Plan, lines ...string) {
	if err := os.WriteFile(filepath.Join(dir, "work", "Containerfile"), []byte("FROM "+p.Bases[0]+"\n"+strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func boxLog(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "build.log"))
	return string(b)
}

// A RUN that asks for the host's network gets the builder's, which is the wall; a FROM or COPY --from of anything but the declared bases fails (--pull=never, own store).
func TestBoxTheWallHoldsForEveryRun(t *testing.T) {
	p, dir := boxPlan(t, 10, 1024)
	boxRecipe(t, dir, p,
		`RUN --network=host sh -c 'if wget -T5 -q -O /dev/null http://1.1.1.1/; then echo ESCAPED; exit 1; fi; echo walled'`,
		`RUN sh -c 'if wget -T5 -q -O /dev/null http://1.1.1.1/; then echo ESCAPED; exit 1; fi; echo walled'`)
	if err := RunJob(context.Background(), dir, nil); err != nil {
		t.Fatalf("%v\n%s", err, boxLog(dir))
	}
	if exec.Command("podman", "image", "exists", p.Ref).Run() != nil {
		t.Fatal("the built image is not in the app's store")
	}
	for name, line := range map[string]string{"remote FROM": "FROM docker.io/library/busybox:1.36", "remote COPY --from": "COPY --from=docker.io/library/busybox:1.36 /bin/busybox /bb"} {
		boxRecipe(t, dir, p, line)
		if err := RunJob(context.Background(), dir, nil); err == nil {
			t.Fatalf("%s built:\n%s", name, boxLog(dir))
		}
	}
	if exec.Command("podman", "image", "exists", "docker.io/library/busybox:1.36").Run() == nil {
		t.Fatal("a build pulled an undeclared image (or it was on the box before: remove it and run again)")
	}
}

// D (M5): a build that runs past its limit is stopped and leaves no process behind; a fork loop hits the process limit.
func TestBoxLimitsReachTheRunSteps(t *testing.T) {
	p, dir := boxPlan(t, 1, 64)
	boxRecipe(t, dir, p, `RUN sleep 9999`)
	start := time.Now()
	err := RunJob(context.Background(), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "time limit") || time.Since(start) > 3*time.Minute {
		t.Fatalf("sleep 9999: %v after %s\n%s", err, time.Since(start), boxLog(dir))
	}
	if out, _ := exec.Command("podman", "ps", "-a", "--filter", "name="+p.Container, "--format", "{{.Names}}").CombinedOutput(); strings.TrimSpace(string(out)) != "" {
		t.Fatalf("the builder survived its limit: %s", out)
	}
	if out, err := exec.Command("pgrep", "-u", fmt.Sprint(os.Getuid()), "-f", "sleep 9999").CombinedOutput(); err == nil {
		t.Fatalf("a RUN step survived its build: %s", out)
	}
	boxRecipe(t, dir, p, `RUN sh -c 'i=0; while [ $i -lt 500 ]; do sleep 30 & i=$((i+1)); done; wait'`)
	err = RunJob(context.Background(), dir, nil)
	if l := boxLog(dir); err == nil || !(strings.Contains(l, "can't fork") || strings.Contains(l, "Resource temporarily unavailable") || strings.Contains(l, "Cannot fork")) {
		t.Fatalf("fork loop: %v\n%s", err, l)
	}
}

// Box test (AO_BOX_IMAGEBUILD=1, AO_BOX_BASE = ops/pins.txt IMG_ALPINE; AO_BOX_DEBIAN_TOOLS an image with no label that has bash and jq, default localhost/ao-tools-build:1):
// the check of a real image under the run walls, offline. alpine has no bash and no jq and is said so by name; a debian with them and no label lacks nothing.
func TestBoxTheCheckReadsARealImage(t *testing.T) {
	if os.Getenv("AO_BOX_IMAGEBUILD") != "1" {
		t.Skip("box test: set AO_BOX_IMAGEBUILD=1 and AO_BOX_BASE")
	}
	c := &Checker{Podman: "podman", Seccomp: os.Getenv("AO_SECCOMP_BROWSER")}
	needs := []string{"bash", "jq", "sed", "timeout", "mktemp", "md5sum"} // ops/harness-stage.sh's manifests
	tools := os.Getenv("AO_BOX_DEBIAN_TOOLS")
	if tools == "" {
		tools = "localhost/ao-tools-build:1"
	}
	if lab, _ := exec.Command("podman", "image", "inspect", tools, "--format", `{{index .Labels "ao.runtime"}}`).Output(); strings.TrimSpace(string(lab)) != "<no value>" && strings.TrimSpace(string(lab)) != "" {
		t.Fatalf("%s carries a runtime label (%s): the test needs an image without one", tools, lab)
	}
	for img, want := range map[string][]string{os.Getenv("AO_BOX_BASE"): {"bash", "jq"}, tools: {}} {
		got, err := c.probe(context.Background(), fmt.Sprintf("aobox-imgcheck-%d", time.Now().UnixNano()), img, needs)
		if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: missing %v (%v), want %v", img, got, err, want)
		}
	}
}
