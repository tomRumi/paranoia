package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
)

// scratchProbe: what a researcher-shaped run (ro, a scratch volume at /state, open egress) can and cannot write, and what it reaches through the proxy.
const scratchProbe = `
echo "scratch_write $(mkdir -p /state/scratch && echo kept > /state/scratch/f 2>/dev/null && echo yes || echo no)"
echo "scratch_read $(cat /state/scratch/f 2>/dev/null || echo none)"
echo "work_write $(touch /work/x 2>/dev/null && echo yes || echo no)"
echo "inbox_write $(touch /inbox/x 2>/dev/null && echo yes || echo no)"
echo "config_write $(touch /config/x 2>/dev/null && echo yes || echo no)"
echo "etc_write $(touch /etc/x 2>/dev/null && echo yes || echo no)"
echo "page $(curl -s -m 8 -x http://egress:3128 http://allowed.wall.test:8080/ -o /dev/null -w '%{http_code}')"
`

// Slice 10, against real podman and the real squid: a read-only run with a scratch volume writes only in its volume (and its own outbox), reaches the open web through the proxy, and what it
// wrote is in the volume and nowhere else on the host: the next run of the same volume reads it, and once the volume is removed nothing of it exists. Runs with the wall stack
// (ci/features/broker/walls.sh).
func TestWallAScratchVolumeIsTheOnlyPlaceAReadOnlyRunWritesAndRemovingItLeavesNothing(t *testing.T) {
	wd := wallWorld(t)
	vol := "ao-scratch-ci-wall-" + strings.ReplaceAll(filepath.Base(t.TempDir()), "_", "-")
	t.Cleanup(func() { exec.Command("podman", "volume", "rm", "-f", vol).Run() })
	wd.w.Open = func(context.Context, contract.WakeSpec) (bool, error) { return true, nil }
	defer func() { wd.w.Open = nil }()
	run := func() map[string]string {
		sp, name := wd.spec("ro", wd.env)
		sp.CardUID, sp.ScratchVolume = "", vol // no host workspace: the run's own directory, and the volume at /state
		wd.hostsFor[name] = nil
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		sp, err := wd.w.Prepare(ctx, sp)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		os.WriteFile(filepath.Join(wd.runDir, name, "config", "probe.sh"), []byte(scratchProbe), 0o644)
		p := &probe{w: wd, sp: sp, name: name}
		t.Cleanup(func() {
			c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			wd.w.Stop(c, name, time.Second)
			wd.w.Remove(c, name)
			os.RemoveAll(filepath.Join(wd.runDir, name))
		})
		if _, err := os.Stat(filepath.Join(wd.runDir, name, "state")); err == nil {
			t.Error("the run has a state directory on the host")
		}
		return lines(p.run(60 * time.Second))
	}
	first := run()
	if first["scratch_write"] != "yes" || first["scratch_read"] != "kept" {
		t.Errorf("the run could not use its scratch volume: %v", first)
	}
	for _, k := range []string{"work_write", "inbox_write", "config_write", "etc_write"} {
		if first[k] != "no" {
			t.Errorf("%s: a read-only run wrote there: %v", k, first)
		}
	}
	if first["page"] != "200" {
		t.Errorf("the open web through the proxy answered %q, want 200", first["page"])
	}
	mp := podman(t, "volume", "inspect", "--format", "{{.Mountpoint}}", vol)
	if b, err := os.ReadFile(filepath.Join(mp, "scratch", "f")); err != nil || string(b) != "kept\n" {
		t.Errorf("what the run wrote is not in its volume: %q %v", b, err)
	}
	if again := run(); again["scratch_read"] != "kept\n" && again["scratch_read"] != "kept" {
		t.Errorf("a second run of the same volume does not see the first one's file: %v", again)
	}
	if err := wd.w.RemoveScratchVolume(context.Background(), vol); err != nil {
		t.Fatal(err)
	}
	if out, _ := exec.Command("podman", "volume", "exists", vol).CombinedOutput(); exec.Command("podman", "volume", "exists", vol).Run() == nil {
		t.Errorf("the volume is still there after its removal: %s", out)
	}
	if _, err := os.Stat(mp); err == nil {
		t.Errorf("the volume's files are still on the host at %s", mp)
	}
}

// The tools of the researcher's image (the box image ao-tools-review:2, environment deputy-ops): git, curl, and headless Chromium that renders a page the JavaScript of which makes its
// content (without its sandbox: the wall stack has no browser seccomp profile). Needs the wall stack and AO_WALL_RESEARCH_IMAGE (that image, with its digest); without the image it is skipped. A real clone over https is not part of it: the wall stack has no
// public host.
func TestWallTheResearchImageHasGitCurlAndAChromiumThatRunsJavaScript(t *testing.T) {
	wd := wallWorld(t)
	img := os.Getenv("AO_WALL_RESEARCH_IMAGE")
	if img == "" {
		t.Skip("AO_WALL_RESEARCH_IMAGE is not set: the research image is not part of this wall stack")
	}
	script := `
echo "git $(git --version | cut -d' ' -f3)"
mkdir -p /state/scratch && cd /state/scratch && git init -q src && cd src && git -c user.email=a@b -c user.name=n commit -q --allow-empty -m m && cd .. && git clone -q src copy && echo "clone yes"
echo "curl $(curl --version | head -1 | cut -d' ' -f2)"
CH=$(ls /opt/pw-browsers/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell | head -1)
echo "chromium $(HOME=/state $CH --headless --no-sandbox --dump-dom 'data:text/html,<body><script>document.body.textContent=String(6*7)</script></body>' 2>/dev/null | tr -d '\n')"
`
	wd.w.Limits = func(contract.WakeSpec) Limits { return Limits{Memory: "256m", CPUs: "1", Pids: 256} } // the browser starts more threads the more cores the box has: 66 processes on 8 cores, where 64 hang it
	p := wd.prepare("ro", img, nil, script)
	out := lines(p.run(120 * time.Second))
	if out["git"] == "" || out["clone"] != "yes" || out["curl"] == "" {
		t.Errorf("git or curl is missing or does not work: %v", out)
	}
	if !strings.Contains(out["chromium"], "42") {
		t.Errorf("headless Chromium did not run the page's JavaScript (it answered %q); this wall has no browser seccomp profile, so the test runs it with --no-sandbox: the sandboxed start under that profile is checked in a real research run", out["chromium"])
	}
}
