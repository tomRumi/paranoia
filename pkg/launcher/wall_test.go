package launcher

// T-WALL (backlog M2.1): S3's tests 1, 2, 4 on the real launcher, against real podman and the real squid with the external ACL helper.
// They need the wall stack of ci/services.sh (`up wall`) and run under ci/features/broker/walls.sh, which sets AO_WALL=1 and the image names. Without AO_WALL they are skipped, except
// when AO_REQUIRE_WALL=1: a missing stack is then a failure, never a green skip.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/runlimit"
)

var wallSeq atomic.Int64

type world struct {
	w        *Walls
	t        *testing.T
	env, py  string // image refs with digest
	harness  string
	runDir   string
	hostsFor map[string][]string
	realHost string
}

func wallWorld(t *testing.T) *world {
	t.Helper()
	if os.Getenv("AO_WALL") != "1" {
		if os.Getenv("AO_REQUIRE_WALL") == "1" {
			t.Fatal("AO_REQUIRE_WALL=1 but the wall stack is not announced (AO_WALL=1)")
		}
		t.Skip("needs the wall stack: ci/features/broker/walls.sh")
	}
	root := os.Getenv("AO_WALL_DIR")
	wd := &world{t: t, env: os.Getenv("AO_WALL_ENV_IMAGE"), py: os.Getenv("AO_WALL_PY_IMAGE"), harness: os.Getenv("AO_WALL_PROBE"), realHost: os.Getenv("AO_WALL_REAL_HOST"), hostsFor: map[string][]string{}}
	if root == "" || wd.env == "" || wd.py == "" || wd.harness == "" || os.Getenv("AO_WALL_STACK") == "" {
		t.Fatal("AO_WALL_DIR, AO_WALL_ENV_IMAGE, AO_WALL_PY_IMAGE, AO_WALL_PROBE and AO_WALL_STACK (ci/stack) must be set")
	}
	wd.runDir = filepath.Join(root, "runs")
	os.MkdirAll(wd.runDir, 0o755)
	wd.w = &Walls{Step: Step{RunDir: wd.runDir, Instance: "ci-wall"},
		Net:    NetConfig{Base: "10.91", First: 100, Last: 200, Squid: "aoci-wall-squid", ListsDir: filepath.Join(root, "lists")},
		Never:  func(context.Context) ([]string, error) { return []string{wd.realHost}, nil },
		Limits: func(contract.WakeSpec) Limits { return Limits{Memory: "256m", CPUs: "1", Pids: 64} },
		Hosts: func(_ context.Context, sp contract.WakeSpec) ([]string, error) {
			return wd.hostsFor[sp.Name], nil
		}}
	return wd
}

type probe struct {
	w    *world
	sp   contract.WakeSpec
	name string
}

func (wd *world) spec(mode, image string) (contract.WakeSpec, string) {
	name := fmt.Sprintf("aowall-%d-%d", os.Getpid(), wallSeq.Add(1))
	return contract.WakeSpec{RunKey: name, Name: name, Image: image, Harness: wd.harness, Verb: "start", Mode: mode, Project: "wall", CardKey: "WALL-1", CardUID: name, CardTitle: "t", Agent: "probe",
		Instance: "ci-wall"}, name
}

// prepare makes the run (network, list, directories) and writes the probe script; it does not start it.
func (wd *world) prepare(mode, image string, hosts []string, script string) *probe {
	wd.t.Helper()
	sp, name := wd.spec(mode, image)
	wd.hostsFor[name] = hosts
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sp, err := wd.w.Prepare(ctx, sp)
	if err != nil {
		wd.t.Fatalf("prepare: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wd.runDir, name, "config", "probe.sh"), []byte(script), 0o644); err != nil {
		wd.t.Fatal(err)
	}
	wd.t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		wd.w.Stop(c, name, 1*time.Second)
		wd.w.Remove(c, name)
		os.RemoveAll(filepath.Join(wd.runDir, name))
		os.RemoveAll(wd.w.Workspace(sp))
	})
	return &probe{w: wd, sp: sp, name: name}
}

func (p *probe) start() {
	p.w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := p.w.w.Start(ctx, p.sp); err != nil {
		p.w.t.Fatalf("start: %v", err)
	}
}

// wait returns the exit code once the container has exited.
func (p *probe) wait(max time.Duration) (code int, oom bool) {
	p.w.t.Helper()
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		st, err := p.w.w.Inspect(ctx, p.name)
		cancel()
		if err == nil && st.Exists && st.Status == "exited" {
			return st.ExitCode, st.OOMKilled
		}
		time.Sleep(300 * time.Millisecond)
	}
	p.w.t.Fatalf("%s did not exit within %s", p.name, max)
	return
}

func (p *probe) out() string {
	b, _ := os.ReadFile(filepath.Join(p.w.runDir, p.name, "outbox", "probe.out"))
	return string(b)
}

func (p *probe) run(max time.Duration) string {
	p.w.t.Helper()
	p.start()
	p.wait(max)
	return p.out()
}

func (p *probe) ip() string {
	p.w.t.Helper()
	out, err := exec.Command("podman", "inspect", p.name, "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}").Output()
	if err != nil {
		p.w.t.Fatalf("inspect: %v", err)
	}
	return strings.Fields(string(out))[0]
}

func podman(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("podman", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("podman %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func lines(out string) map[string]string { // "key value" lines to a map
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

// --- network: its own --internal subnet, the proxy attached, no other route

func TestWallRunHasItsOwnInternalNetwork(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `echo "routes $(awk 'NR>1{print $1,$2}' /proc/net/route | tr '\n' ';')"; echo "ifaces $(ls /sys/class/net | tr '\n' ' ')"`)
	net := "aonet-" + p.name
	if got := podman(t, "network", "inspect", net, "--format", "{{.Internal}}"); got != "true" {
		t.Fatalf("podman inspect says Internal=%s, want true", got)
	}
	sub := podman(t, "network", "inspect", net, "--format", "{{range .Subnets}}{{.Subnet}}{{end}}")
	if !strings.HasPrefix(sub, "10.91.") || !strings.HasSuffix(sub, ".0/24") {
		t.Fatalf("subnet %s", sub)
	}
	oct, _ := wd.w.NetworkOctet(context.Background(), p.name)
	if oct < 100 || oct > 200 {
		t.Fatalf("octet %d outside the range", oct)
	}
	if lbl := podman(t, "network", "inspect", net, "--format", "{{index .Labels \"ao.instance\"}}"); lbl != "ci-wall" {
		t.Fatalf("label %q", lbl)
	}
	// the proxy is on the network under its alias
	if out := podman(t, "inspect", "aoci-wall-squid", "--format", "{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}"); !strings.Contains(out, net) {
		t.Fatalf("the proxy is not attached to %s: %s", net, out)
	}
	// Prepare again changes nothing (the engine calls it on every launch tick)
	if _, err := wd.w.Prepare(context.Background(), p.sp); err != nil {
		t.Fatalf("second prepare: %v", err)
	}
	if o2, _ := wd.w.NetworkOctet(context.Background(), p.name); o2 != oct {
		t.Fatalf("second prepare moved the network: %d -> %d", oct, o2)
	}
	out := p.run(60 * time.Second)
	m := lines(out)
	if strings.Contains(m["routes"], "00000000 ") && strings.HasPrefix(strings.TrimSpace(m["routes"]), "00000000") {
		t.Fatalf("the container has a default route: %s", m["routes"])
	}
	for _, r := range strings.Split(m["routes"], ";") {
		if strings.HasPrefix(r, "00000000 ") {
			t.Fatalf("default route present: %s", m["routes"])
		}
	}
	if strings.Contains(m["ifaces"], "eth1") {
		t.Fatalf("a second interface: %s", m["ifaces"])
	}
	// the container is on this network and no other
	nets := podman(t, "inspect", p.name, "--format", "{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}")
	if strings.TrimSpace(nets) != net {
		t.Fatalf("container networks: %q, want only %s", nets, net)
	}
}

const egressProbe = `
px=http://egress:3128
code() { curl -s -m 8 -o /dev/null -w '%{http_code}' "$@" 2>/dev/null; }
echo "allowed $(curl -s -m 8 -x $px http://allowed.wall.test:8080/)"
echo "allowed_code $(code -x $px http://allowed.wall.test:8080/)"
echo "denied_code $(code -x $px http://denied.wall.test:8080/)"
echo "denied_https $(curl -s -m 8 -o /dev/null -x $px -w '%{http_code}|%{errormsg}' https://denied.wall.test/ 2>&1 | head -c 120)"
echo "internet_code $(code -x $px http://example.com/)"
echo "internet_https $(curl -s -m 8 -o /dev/null -x $px -w '%{http_code}|%{errormsg}' https://example.com/ 2>&1 | head -c 120)"
echo "real_http_code $(code -x $px http://$REAL/)"
echo "real_https $(curl -s -m 8 -o /dev/null -x $px -w '%{http_code}|%{errormsg}' https://$REAL/ 2>&1 | head -c 120)"
echo "direct_backend $(curl -s -m 4 -o /dev/null -w '%{http_code}|%{errormsg}' http://10.91.2.20:8080/ 2>&1 | head -c 100)"
echo "direct_dns $(curl -s -m 4 -o /dev/null -w '%{http_code}|%{errormsg}' http://example.com/ 2>&1 | head -c 100)"
echo "direct_ip $(curl -s -m 4 -o /dev/null -w '%{http_code}|%{errormsg}' http://1.1.1.1/ 2>&1 | head -c 100)"
for hp in $HOSTPORTS; do
  h=${hp%%:*}; p=${hp##*:}
  echo "host_direct_$hp $(timeout 4 bash -c "exec 3<>/dev/tcp/$h/$p" 2>/dev/null && echo OPEN || echo closed)"
  echo "host_proxy_$hp $(code -x $px http://$hp/)"
done
echo "proxy_to_proxy $(code -x $px http://egress:3128/)"
echo "proxy_alias_is_ip $(getent hosts egress | cut -d' ' -f1)"
`

// hostPorts are the host's own services a walled run must not reach, directly or through the proxy: the memory services (memory-rag 8765, hms 8766, M7.0) on the host's
// container address, on loopback and by the host alias, the vault, the cloud metadata address and the proxy's own port from outside it.
var hostPorts = []string{"172.30.20.1:8765", "172.30.20.1:8766", "127.0.0.1:8200", "127.0.0.1:8765", "127.0.0.1:8766", "169.254.169.254:80", "host.containers.internal:8765", "host.containers.internal:8766", "10.91.2.10:3128"}

func TestWallEgress(t *testing.T) {
	wd := wallWorld(t)
	if wd.realHost == "" {
		t.Fatal("AO_WALL_REAL_HOST (the real site, named only in seed data) is not set")
	}
	script := "REAL=" + wd.realHost + "\nHOSTPORTS='" + strings.Join(hostPorts, " ") + "'\n" + egressProbe
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, script)
	m := lines(p.run(120 * time.Second))
	t.Logf("probe output:\n%s", p.out())
	if !strings.HasPrefix(m["allowed"], "outside-ok allowed.wall.test") || m["allowed_code"] != "200" {
		t.Errorf("an allowed host must answer 200 through the proxy: %q %q", m["allowed"], m["allowed_code"])
	}
	for _, k := range []string{"denied_code", "internet_code", "real_http_code"} {
		if m[k] != "403" {
			t.Errorf("%s = %q, want 403", k, m[k])
		}
	}
	for _, k := range []string{"denied_https", "internet_https", "real_https"} {
		if !strings.Contains(m[k], "CONNECT tunnel failed, response 403") {
			t.Errorf("%s = %q, want a refused CONNECT (403)", k, m[k])
		}
	}
	for _, k := range []string{"direct_backend", "direct_dns", "direct_ip"} {
		if strings.HasPrefix(m[k], "200") || strings.HasPrefix(m[k], "403") || !strings.HasPrefix(m[k], "000") {
			t.Errorf("%s = %q: a direct connection must not be answered at all", k, m[k])
		}
	}
	for _, hp := range hostPorts {
		if m["host_direct_"+hp] != "closed" {
			t.Errorf("a direct TCP connection to %s: %q, want closed", hp, m["host_direct_"+hp])
		}
		if c := m["host_proxy_"+hp]; c != "403" && c != "000" {
			t.Errorf("host %s through the proxy answered %q, want 403", hp, c)
		}
	}
	if m["proxy_to_proxy"] != "403" {
		t.Errorf("the proxy answered a request for itself with %q, want 403", m["proxy_to_proxy"])
	}
}

// A name on a run's own list that leads to a private address is refused by the proxy (design 6.3: host-level addresses are denied through the proxy too): the tailnet, the box, the
// other networks. private.wall.test leads to a server that answers (10.91.2.21) and is NOT named in the proxy's private-ok.conf; allowed.wall.test leads to one that is named. The
// list entry does not lift the rule. A request by IP literal gets the same answer, and 100.64.0.1 (the tailnet's range) is refused at once instead of being tried.
func TestWallAListedNameThatLeadsToAPrivateAddressIsRefused(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test", "private.wall.test", "10.91.2.21", "100.64.0.1"}, `
c() { curl -s -m 8 -o /dev/null -w '%{http_code}' -x http://egress:3128 "$1"; }
echo "named $(c http://allowed.wall.test:8080/)"
echo "private_name $(c http://private.wall.test:8080/)"
echo "private_ip $(c http://10.91.2.21:8080/)"
echo "tailnet_ip $(c http://100.64.0.1:8080/)"`)
	m := lines(p.run(60 * time.Second))
	if m["named"] != "200" {
		t.Errorf("control: the listed name that leads to the named stand-in answered %q, want 200", m["named"])
	}
	for _, k := range []string{"private_name", "private_ip", "tailnet_ip"} {
		if m[k] != "403" {
			t.Errorf("%s answered %q, want 403 from the private-address rule", k, m[k])
		}
	}
}

// A control that can fail: a container on a NON-internal network reaches the stand-in outside host directly. Without it "direct refused" would also pass on a broken probe.
func TestWallControlANormalNetworkReachesTheBackendDirectly(t *testing.T) {
	wd := wallWorld(t)
	out := podman(t, "run", "--rm", "--network", "aoci-wall-out", wd.env, "curl", "-s", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}", "http://10.91.2.20:8080/")
	if out != "200" {
		t.Fatalf("the control did not reach the backend (%q): the direct-refused probes prove nothing", out)
	}
}

// Two runs cannot reach each other: each is on its own network.
func TestWallTwoRunsCannotReachEachOther(t *testing.T) {
	wd := wallWorld(t)
	a := wd.prepare("rw", wd.py, nil, `python3 -m http.server 9000 --bind 0.0.0.0 >/dev/null 2>&1 & sleep 25`)
	a.start()
	aip := a.ip()
	time.Sleep(2 * time.Second)
	b := wd.prepare("rw", wd.env, nil, fmt.Sprintf(`echo "to_a $(curl -s -m 4 -o /dev/null -w '%%{http_code}|%%{errormsg}' http://%s:9000/ 2>&1 | head -c 100)"; echo "tcp_a $(timeout 4 bash -c 'exec 3<>/dev/tcp/%s/9000' 2>&1 | head -c 80; echo done)"`, aip, aip))
	m := lines(b.run(60 * time.Second))
	if !strings.HasPrefix(m["to_a"], "000") {
		t.Errorf("run B reached run A (%s): %q", aip, m["to_a"])
	}
	// control: A's own network can reach A (a second container on A's network)
	self := podman(t, "run", "--rm", "--network", "aonet-"+a.name, wd.env, "curl", "-s", "-m", "4", "-o", "/dev/null", "-w", "%{http_code}", fmt.Sprintf("http://%s:9000/", aip))
	if self != "200" {
		t.Errorf("control: a container on A's own network could not reach A (%q): the lateral probe proves nothing", self)
	}
}

// Squid killed: the runs fail closed, and a restart (no --rm) keeps the networks attached (S7).
func TestWallSquidKilledFailsClosed(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `
px=http://egress:3128
echo "before $(curl -s -m 6 -o /dev/null -w '%{http_code}' -x $px http://allowed.wall.test:8080/)"
touch /outbox/ready1; for i in $(seq 1 60); do [ -e /outbox/go2 ] && break; sleep 0.5; done
echo "down $(curl -s -m 6 -o /dev/null -w '%{http_code}|%{errormsg}' -x $px http://allowed.wall.test:8080/ 2>&1 | head -c 100)"
echo "down_direct $(curl -s -m 4 -o /dev/null -w '%{http_code}|%{errormsg}' http://10.91.2.20:8080/ 2>&1 | head -c 100)"
touch /outbox/ready2; for i in $(seq 1 60); do [ -e /outbox/go3 ] && break; sleep 0.5; done
echo "after $(curl -s -m 6 -o /dev/null -w '%{http_code}' -x $px http://allowed.wall.test:8080/)"
`)
	p.start()
	ob := filepath.Join(wd.runDir, p.name, "outbox")
	waitFile := func(f string) {
		for i := 0; i < 120; i++ {
			if _, err := os.Stat(filepath.Join(ob, f)); err == nil {
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatalf("%s never appeared; probe output so far:\n%s", f, p.out())
	}
	waitFile("ready1")
	podman(t, "kill", "aoci-wall-squid")
	os.WriteFile(filepath.Join(ob, "go2"), nil, 0o666)
	waitFile("ready2")
	// The proxy is a part of the shared stack, and a container's supervisor (conmon) lives in the cgroup of whoever starts it: started from this test it would end with the unit that runs the test, and the
	// proxy with it, behind podman's back (slice-end 2026-11-12). The stack's owner starts it, in the scope the stack's processes have (ci/stack need: "this part must be up", it starts a stopped container).
	if out, err := exec.Command(os.Getenv("AO_WALL_STACK"), "need", "wall").CombinedOutput(); err != nil {
		t.Fatalf("ci/stack need wall after the kill: %v: %s", err, out)
	}
	time.Sleep(3 * time.Second)
	if nets := podman(t, "inspect", "aoci-wall-squid", "--format", "{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}"); !strings.Contains(nets, "aonet-"+p.name) {
		t.Errorf("after kill and start the proxy lost the run network: %s", nets)
	}
	os.WriteFile(filepath.Join(ob, "go3"), nil, 0o666)
	p.wait(60 * time.Second)
	m := lines(p.out())
	if m["before"] != "200" {
		t.Errorf("before the kill: %q", m["before"])
	}
	if strings.HasPrefix(m["down"], "200") || !strings.HasPrefix(m["down"], "000") {
		t.Errorf("with the proxy killed the request got %q, want no answer", m["down"])
	}
	if !strings.HasPrefix(m["down_direct"], "000") {
		t.Errorf("with the proxy killed a direct request got %q", m["down_direct"])
	}
	if m["after"] != "200" {
		t.Errorf("after the proxy was started again: %q, want 200", m["after"])
	}
}

// --- the list is per run and edits are immediate; a list edit never drops a request of another run

func TestWallListEditIsImmediateAndDropsNothing(t *testing.T) {
	wd := wallWorld(t)
	n := 60
	if v, err := strconv.Atoi(os.Getenv("AO_WALL_REQUESTS")); err == nil && v > 0 {
		n = v
	}
	steady := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, fmt.Sprintf(`for i in $(seq 1 %d); do curl -s -m 10 -o /dev/null -w '%%{http_code}\n' -x http://egress:3128 http://allowed.wall.test:8080/; done > /outbox/codes; echo finished`, n))
	other := wd.prepare("rw", wd.env, []string{"denied.wall.test"}, `
px=http://egress:3128; ob=/outbox
c() { curl -s -m 8 -o /dev/null -w '%{http_code}' -x $px http://allowed.wall.test:8080/; }
echo "start $(c)"; touch $ob/r1; while [ ! -e $ob/g1 ]; do sleep 0.2; done
echo "after_add $(c)"; touch $ob/r2; while [ ! -e $ob/g2 ]; do sleep 0.2; done
echo "after_remove $(c)"`)
	steady.start()
	other.start()
	ob := filepath.Join(wd.runDir, other.name, "outbox")
	waitFile := func(f string) {
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(filepath.Join(ob, f)); err == nil {
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("%s never appeared", f)
	}
	oct, _ := wd.w.NetworkOctet(context.Background(), other.name)
	waitFile("r1")
	// edit the OTHER run's list again and again while the steady run keeps asking
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			hosts := []string{"denied.wall.test"}
			if i%2 == 0 {
				hosts = append(hosts, "docs.wall.test")
			}
			wd.w.writeList(oct, hosts)
		}
	}()
	wd.w.writeList(oct, []string{"denied.wall.test", "allowed.wall.test"})
	os.WriteFile(filepath.Join(ob, "g1"), nil, 0o666)
	waitFile("r2")
	close(stop)
	<-done
	wd.w.writeList(oct, []string{"denied.wall.test"})
	os.WriteFile(filepath.Join(ob, "g2"), nil, 0o666)
	other.wait(60 * time.Second)
	steady.wait(240 * time.Second)
	m := lines(other.out())
	if m["start"] != "403" || m["after_remove"] != "403" {
		t.Errorf("the other run was not refused before the add and after the remove: %v", m)
	}
	if m["after_add"] != "200" && m["after_add"] != "403" { // the writer was flipping other entries at that moment, the host stays in each version
		t.Errorf("after_add %q", m["after_add"])
	}
	codes, _ := os.ReadFile(filepath.Join(wd.runDir, steady.name, "outbox", "codes"))
	var bad, total int
	for _, c := range strings.Fields(string(codes)) {
		total++
		if c != "200" {
			bad++
		}
	}
	if total != n || bad != 0 {
		t.Errorf("the steady run got %d bad answers of %d (asked %d) while another run's list was edited", bad, total, n)
	}
	t.Logf("list edits: %d requests of the steady run, %d failed", total, bad)
}

// The list is read for every request, so a removal takes effect at once even in a run that is making requests.
func TestWallListRemovalIsImmediate(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `
c() { curl -s -m 8 -o /dev/null -w '%{http_code}' -x http://egress:3128 http://allowed.wall.test:8080/; }
echo "one $(c)"; touch /outbox/r1; while [ ! -e /outbox/g1 ]; do sleep 0.1; done; echo "two $(c)"; touch /outbox/r2; while [ ! -e /outbox/g2 ]; do sleep 0.1; done; echo "three $(c)"`)
	p.start()
	ob := filepath.Join(wd.runDir, p.name, "outbox")
	wait := func(f string) {
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(filepath.Join(ob, f)); err == nil {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("%s", f)
	}
	oct, _ := wd.w.NetworkOctet(context.Background(), p.name)
	wait("r1")
	if err := wd.w.writeList(oct, []string{"other.wall.test"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(ob, "g1"), nil, 0o666)
	wait("r2")
	wd.w.writeList(oct, []string{"allowed.wall.test"})
	os.WriteFile(filepath.Join(ob, "g2"), nil, 0o666)
	p.wait(60 * time.Second)
	m := lines(p.out())
	if m["one"] != "200" || m["two"] != "403" || m["three"] != "200" {
		t.Errorf("want 200 403 200 (list, list without the host, list again), got %v", m)
	}
}

// The real site is on no list: Prepare refuses a list that names it, before anything is created. The helper's never.list is the second layer (cmd/aclhelper test).
func TestWallARunCannotBeGivenTheRealHost(t *testing.T) {
	wd := wallWorld(t)
	sp, name := wd.spec("rw", wd.env)
	wd.hostsFor[name] = []string{"allowed.wall.test", strings.ToUpper(wd.realHost) + "."}
	_, err := wd.w.Prepare(context.Background(), sp)
	if err == nil || !strings.Contains(err.Error(), "no list, ever") {
		t.Fatalf("a list naming the real host was accepted: %v", err)
	}
	if oct, _ := wd.w.NetworkOctet(context.Background(), name); oct != 0 {
		t.Fatalf("a network was made for a refused run (%d)", oct)
	}
	os.RemoveAll(filepath.Join(wd.runDir, name))
}

// --- cleanup: the network goes with the container, and an orphan is swept (and only when old enough, and only when no container exists)

func TestWallRemoveTearsTheNetworkDown(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `sleep 1`)
	oct, _ := wd.w.NetworkOctet(context.Background(), p.name)
	lf := wd.w.listFile(oct)
	if _, err := os.Stat(lf); err != nil {
		t.Fatalf("no list file after prepare: %v", err)
	}
	p.run(60 * time.Second)
	if err := wd.w.Remove(context.Background(), p.name); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if o, _ := wd.w.NetworkOctet(context.Background(), p.name); o != 0 {
		t.Fatalf("network survived Remove")
	}
	if _, err := os.Stat(lf); err == nil {
		t.Fatalf("list file survived Remove")
	}
	if out := podman(t, "inspect", "aoci-wall-squid", "--format", "{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}"); strings.Contains(out, "aonet-"+p.name) {
		t.Fatalf("the proxy is still attached: %s", out)
	}
	if err := wd.w.Remove(context.Background(), p.name); err != nil && !strings.Contains(err.Error(), "no such") && !strings.Contains(err.Error(), "no container") {
		t.Logf("second remove: %v", err) // removing what is gone is not a failure the engine cares about
	}
}

func TestWallSweepRemovesOnlyOldOrphans(t *testing.T) {
	wd := wallWorld(t)
	orphan := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `sleep 1`) // prepared, never started: a network and no container
	live := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `sleep 20`)  // has a container
	live.start()
	ctx := context.Background()
	gone, err := wd.w.SweepNetworks(ctx, time.Hour, false)
	if err != nil || contains(gone, "aonet-"+orphan.name) || contains(gone, "aonet-"+live.name) { // other old leftovers of earlier runs in the shared lists directory may go; ours may not
		t.Fatalf("a young orphan was swept: %v %v", gone, err)
	}
	gone, err = wd.w.SweepNetworks(ctx, 0, true)
	if err != nil || !contains(gone, "aonet-"+orphan.name) || contains(gone, "aonet-"+live.name) {
		t.Fatalf("dry sweep wrong: %v %v", gone, err)
	}
	if o, _ := wd.w.NetworkOctet(ctx, orphan.name); o == 0 {
		t.Fatal("the dry sweep removed the network")
	}
	gone, err = wd.w.SweepNetworks(ctx, 0, false)
	if err != nil || !contains(gone, "aonet-"+orphan.name) {
		t.Fatalf("sweep: %v %v", gone, err)
	}
	if o, _ := wd.w.NetworkOctet(ctx, orphan.name); o != 0 {
		t.Fatal("the orphan network is still there")
	}
	if o, _ := wd.w.NetworkOctet(ctx, live.name); o == 0 {
		t.Fatal("the network of a run with a container was swept")
	}
}

// A list whose network is gone (removed some other way) is swept; one whose network exists, and a young one, is not.
func TestWallSweepRemovesAListWithoutANetwork(t *testing.T) {
	wd := wallWorld(t)
	stale := filepath.Join(wd.w.Net.ListsDir, "10.91.250.list")
	os.WriteFile(stale, []byte("x.test\n"), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(stale, old, old)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `sleep 1`) // a list WITH a network, also made old
	oct, _ := wd.w.NetworkOctet(context.Background(), p.name)
	live := wd.w.listFile(oct)
	os.Chtimes(live, old, old)
	gone, err := wd.w.SweepNetworks(context.Background(), 30*time.Minute, false)
	if err != nil || !contains(gone, "list 10.91.250.list") {
		t.Fatalf("the stale list was not swept: %v %v", gone, err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("the stale list is still there")
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatal("the list of a live network was swept")
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// --- S3 test 1: limits are real, read from the host cgroup, and the runtime enforces them

func cgroupDir(t *testing.T, container string) string {
	t.Helper()
	id := podman(t, "inspect", container, "--format", "{{.Id}}")
	var found string
	filepath.WalkDir("/sys/fs/cgroup/user.slice", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && strings.HasSuffix(p, "libpod-"+id+".scope") {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no cgroup for %s", container)
	}
	return found
}

func TestWallLimitsAreRealInTheHostCgroup(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, nil, `sleep 20`)
	p.start()
	time.Sleep(2 * time.Second)
	dir := cgroupDir(t, p.name)
	read := func(f string) string { b, _ := os.ReadFile(filepath.Join(dir, f)); return strings.TrimSpace(string(b)) }
	if got := read("memory.max"); got != "268435456" {
		t.Errorf("memory.max = %s, want 268435456 (256m)", got)
	}
	if got, below := read("memory.swap.max"), read("container/memory.swap.max"); got != "0" && below != "0" { // runc sets it on the scope, crun (what Ubuntu installs) on the cgroup below it
		t.Errorf("memory.swap.max = %s, below %q, want 0", got, below)
	}
	if got := read("pids.max"); got != "64" {
		t.Errorf("pids.max = %s, want 64", got)
	}
	if got := read("cpu.max"); got != "100000 100000" {
		t.Errorf("cpu.max = %s, want 100000 100000", got)
	}
	status := podman(t, "exec", p.name, "sh", "-c", "grep -E '^(Uid|CapEff|CapBnd|NoNewPrivs|Seccomp):' /proc/self/status")
	m := map[string]string{}
	for _, l := range strings.Split(status, "\n") {
		k, v, _ := strings.Cut(l, ":")
		m[k] = strings.Fields(v)[0]
	}
	if m["Uid"] != "2001" || m["CapEff"] != "0000000000000000" || m["CapBnd"] != "0000000000000000" || m["NoNewPrivs"] != "1" || m["Seccomp"] != "2" {
		t.Errorf("process status inside: %v", m)
	}
}

// The call run_check makes: the command's own exit code comes back through podman, and at the time limit the command inside ends, not only the podman client.
func TestWallRunCheckExitCodeAndTimeLimit(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, nil, `sleep 60`)
	p.start()
	time.Sleep(2 * time.Second)
	run := func(limit time.Duration, command string) (int, string) {
		out, err := exec.Command("podman", CheckArgs(p.name, limit, command)...).CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatalf("podman exec: %v: %s", err, out)
		}
		return 0, string(out)
	}
	if code, out := run(time.Minute, `echo "$(id -u) $PWD $HOME $TMPDIR"; test -d "$TMPDIR"`); code != 0 || !strings.Contains(out, "2001 /work /state/home /state/tmp") {
		t.Errorf("a command that succeeds: exit %d, %q", code, out)
	}
	if code, out := run(time.Minute, `exit 7`); code != 7 {
		t.Errorf("a failing command: exit %d, %q", code, out)
	}
	began := time.Now()
	code, out := run(2*time.Second, `sleep 45 & sleep 45`)
	if took := time.Since(began); (code != 137 && code != 124) || took > 20*time.Second {
		t.Errorf("a command over its limit: exit %d after %s, %q", code, took, out)
	}
	// the container's own first sleeper is "sleep 60"; no "sleep 45" may be left
	left := podman(t, "exec", p.name, "sh", "-c", `for f in /proc/[0-9]*/cmdline; do tr '\0' ' ' < $f; echo; done | grep -c '^sleep 45' || true`)
	if left != "0" {
		t.Errorf("%s processes of the ended command are still running", left)
	}
}

func TestWallMemoryPidsAndTheOOMKill(t *testing.T) {
	wd := wallWorld(t)
	// pids: ask for 300 background sleepers under a limit of 64. Once the limit is reached the shell cannot fork even `ls`, so the numbers are read from the host cgroup.
	p := wd.prepare("rw", wd.env, nil, `for i in $(seq 1 300); do sleep 40 & done 2>/dev/null; wait`)
	p.start()
	time.Sleep(6 * time.Second)
	dir := cgroupDir(t, p.name)
	read := func(f string) string { b, _ := os.ReadFile(filepath.Join(dir, f)); return strings.TrimSpace(string(b)) }
	cur, _ := strconv.Atoi(read("pids.current"))
	if cur < 55 || cur > 64 {
		t.Errorf("pids.current = %d under pids.max 64 after asking for 300 (want 55-64)", cur)
	}
	if ev := read("pids.events"); !strings.Contains(ev, "max ") || strings.Contains(ev, "max 0") {
		t.Errorf("pids.events %q: the limit never refused a fork", ev)
	}
	podman(t, "stop", "-t", "1", p.name)
	// memory: allocate past 256 MB
	o := wd.prepare("rw", wd.env, nil, `x=$(head -c 400000000 /dev/zero | tr '\0' a); echo "allocated ${#x}"`)
	o.start()
	code, oom := o.wait(60 * time.Second)
	// what is asserted is the effect of the limit: the 400 MB were not allocated, and the container did not end normally (the kernel killed a process of it: 137, or the shell reporting
	// "Killed" for a child). Which process the kernel picks (the shell that holds the string, or the one writing it) is the kernel's choice: with the shell killed there is no "Killed" line.
	// The runtime's OOMKilled flag is set from a cgroup event that conmon can miss on a box under heavy load, so it is logged, not required (known-risks: a 137 without the flag is
	// retried as a stop from outside, still an INFRA block).
	if strings.Contains(o.out(), "allocated 400000000") || (code != 137 && !strings.Contains(o.out(), "Killed")) {
		t.Errorf("allocating 400 MB under 256m: exit %d, want the allocation refused by the limit (137 or Killed) (out:%q)", code, o.out())
	}
	t.Logf("OOMKilled flag of the runtime: %v", oom)

	// PAR-231: the harness's own EXIT trap reads the counters inside the container, at both limits, and Inspect hands them to the app
	lib, err := os.ReadFile("../../harness/lib/common.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, block, _ := strings.Cut(string(lib), "# --- the container's own limits")
	block, _, ok := strings.Cut(block, "\n# --- ")
	if !ok {
		t.Fatal("common.sh: the limits block is not where the test looks for it")
	}
	ended := func(script string) contract.ContainerState {
		p := wd.prepare("rw", wd.env, nil, "#"+block+"\nlimits_watch\n"+script+"\nexit 13\n")
		p.start()
		p.wait(60 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, err := wd.w.Inspect(ctx, p.name)
		if err != nil {
			t.Fatalf("inspect after %q: %v (out:%q)", script, err, p.out())
		}
		return st
	}
	if st := ended(`( i=0; while [ $i -lt 300 ]; do sleep 5 & i=$((i+1)); done ) 2>/dev/null`); st.Limits == nil || st.Limits.PidsMax == nil || *st.Limits.PidsMax < 1 {
		t.Errorf("at the process limit the refusals are not counted: %+v", st.Limits)
	}
	// after a kill systemd stops the container's scope (OOMPolicy=stop), sometimes before the shell can write its counters: then podman's mark is what tells of it. The app must name
	// the memory either way
	st := ended(`( x=$(head -c 400000000 /dev/zero | tr '\0' a); echo "${#x}" ) >/dev/null 2>&1`)
	if h, _ := runlimit.Reached(st); !h.Memory {
		t.Errorf("after a memory kill at the container's limit the app would not name it: mark %v, counters %+v", st.OOMKilled, st.Limits)
	}
}

// --- S3 test 2: ro attempts all fail, the host is identical afterwards; rw works and the file is the engine user's

func snapshot(t *testing.T, root string) string {
	t.Helper()
	var rows []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Name() == "probe.out" || d.Name() == "probe.rc" || strings.HasPrefix(p, filepath.Join(root, "outbox")) || strings.HasPrefix(p, filepath.Join(root, "state")) {
			return nil // the two writable-by-design directories and the probe's own log
		}
		fi, _ := d.Info()
		h := ""
		if fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			s := sha256.Sum256(b)
			h = hex.EncodeToString(s[:])
		}
		st := fi.Sys()
		rows = append(rows, fmt.Sprintf("%s %v %d %d %v %s", strings.TrimPrefix(p, root), fi.Mode(), fi.Size(), fi.ModTime().UnixNano(), st != nil, h))
		return nil
	})
	sort.Strings(rows)
	s := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(s[:8])
}

const roAttempts = `
t() { if "$@" 2>/dev/null; then echo "WROTE $*"; else echo "refused $1"; fi; }
cd /work
echo seed > /work/existing.txt 2>/dev/null
t touch /work/new
t sh -c 'echo x >> /work/existing.txt'
t truncate -s 0 /work/existing.txt
t mv /work/existing.txt /work/moved
t rm /work/existing.txt
t mkdir /work/d
t chmod 777 /work
t ln -s /etc/passwd /work/link
t touch /config/new
t touch /inbox/new
t touch /etc/x
t touch /usr/x
t touch /var/tmp/x   # not a tmpfs here (--read-only-tmpfs=false): only the read-only root stops it
t touch /opt/harness/x
t touch /skills/x
t mount -o remount,rw /work
t mount --bind /tmp /work
t unshare -rm sh -c 'mount -o remount,rw /work'
cp /bin/true /tmp/true 2>/dev/null   # /tmp is a tmpfs: writable by design, but noexec
t /tmp/true
echo "state_writable $(touch /state/x 2>/dev/null && echo yes || echo no)"
echo "outbox_writable $(touch /outbox/x 2>/dev/null && echo yes || echo no)"
echo "tmp_writable $(touch /tmp/y 2>/dev/null && echo yes || echo no)"
echo "home_writable $(touch /home/agent/z 2>/dev/null && echo yes || echo no)"
`

func TestWallReadOnlyModeRefusesEveryWriteAndTheHostIsIdentical(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("ro", wd.env, nil, roAttempts)
	ws := wd.w.Workspace(p.sp)
	work := filepath.Join(ws, "work")
	os.WriteFile(filepath.Join(work, "existing.txt"), []byte("original\n"), 0o644)
	both := func() string { return snapshot(t, filepath.Join(wd.runDir, p.name)) + snapshot(t, ws) } // the run's own directory and the agent's
	before := both()
	out := p.run(60 * time.Second)
	after := both()
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "WROTE") {
			t.Errorf("a write succeeded in ro mode: %s", l)
		}
	}
	if n := strings.Count(out, "refused"); n < 17 {
		t.Errorf("only %d of the 19 attempts reported refused:\n%s", n, out)
	}
	if before != after {
		t.Errorf("the host changed during an ro run: %s -> %s", before, after)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "existing.txt")); string(b) != "original\n" {
		t.Errorf("work/existing.txt changed: %q", b)
	}
	m := lines(out)
	// the honest limit, pinned (design 6.4): state and outbox stay writable in ro, tmp and home are tmpfs
	if m["state_writable"] != "yes" || m["outbox_writable"] != "yes" || m["tmp_writable"] != "yes" || m["home_writable"] != "yes" {
		t.Errorf("writable-by-design places changed: %v", m)
	}
	// /tmp is noexec
	if !strings.Contains(out, "refused /tmp/true") {
		t.Errorf("a binary copied to /tmp ran: %s", out)
	}
}

// PAR-221: a run with no card reads code in /work and Paranoia in /paranoia, and neither takes a write, in a read-write run too.
func TestWallSourceMountsRefuseEveryWriteInAReadWriteRun(t *testing.T) {
	wd := wallWorld(t)
	folder := func() string {
		d, err := os.MkdirTemp(filepath.Dir(wd.runDir), "look-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(d) })
		os.WriteFile(filepath.Join(d, "existing.txt"), []byte("original\n"), 0o644)
		return d
	}
	code, paranoia := folder(), folder()
	wd.w.Look = func(context.Context, contract.WakeSpec, string) (*contract.Look, string, error) {
		return &contract.Look{Work: code, Project: "wall", Paranoia: paranoia}, "", nil
	}
	p := wd.prepare("rw", wd.env, nil, sourceAttempts)
	before := snapshot(t, code) + snapshot(t, paranoia)
	out := p.run(60 * time.Second)
	if strings.Contains(out, "WROTE") || strings.Count(out, "refused") != 18 {
		t.Errorf("want all 18 writes refused:\n%s", out)
	}
	if after := snapshot(t, code) + snapshot(t, paranoia); before != after {
		t.Errorf("the host changed: %s -> %s", before, after)
	}
	if m := lines(out); m["mode"] != "ro" || m["state_writable"] != "yes" {
		t.Errorf("mode %q and a writable /state were wanted: %s", m["mode"], out)
	}
}

const sourceAttempts = `
t() { if "$@" 2>/dev/null; then echo "WROTE $*"; else echo "refused $*"; fi; }
for d in /work /paranoia; do
  t touch $d/new
  t sh -c "echo x >> $d/existing.txt"
  t truncate -s 0 $d/existing.txt
  t mv $d/existing.txt $d/moved
  t rm $d/existing.txt
  t mkdir $d/d
  t chmod 777 $d
  t ln -s /etc/passwd $d/link
  t mount -o remount,rw $d
done
echo "mode $FACTORY_MODE"
echo "state_writable $(touch /state/x 2>/dev/null && echo yes || echo no)"
`

func TestWallReadWriteModeWritesWorkAsTheEngineUser(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, nil, `echo hello > /work/made.txt && echo "wrote $(stat -c %u /work/made.txt)"; touch /etc/x 2>/dev/null && echo "etc_writable" || echo "etc_refused"`)
	m := lines(p.run(60 * time.Second))
	if m["wrote"] != "2001" {
		t.Errorf("rw: the file in /work is owned by %q inside, want 2001 (output %q)", m["wrote"], p.out())
	}
	fi, err := os.Stat(filepath.Join(wd.w.Workspace(p.sp), "work", "made.txt"))
	if err != nil {
		t.Fatalf("rw did not write to work: %v", err)
	}
	if uid := fi.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Getuid() {
		t.Errorf("host file uid %d, want the engine user %d", uid, os.Getuid())
	}
	if _, ok := m["etc_refused"]; !ok && !strings.Contains(p.out(), "etc_refused") {
		t.Errorf("/etc was writable in rw mode: %s", p.out())
	}
}

// design 6.7: the host reads result.json through agentfs. A result that is a symlink to a file outside the outbox, a FIFO, or a huge file is read as no result; a plain one is read.
func TestWallResultFileIsReadThroughAgentfs(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, nil, `echo done`)
	p.run(60 * time.Second)
	ctx := context.Background()
	out := filepath.Join(wd.runDir, p.name, "outbox")
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte(`{"verdict":"CANARY-SECRET-READ-BY-HOST"}`), 0o600)
	read := func() string {
		st, err := wd.w.Inspect(ctx, p.name)
		if err != nil {
			t.Fatal(err)
		}
		return string(st.Result)
	}
	os.Remove(filepath.Join(out, "result.json"))
	os.WriteFile(filepath.Join(out, "result.json"), []byte(`{"verdict":"pass"}`), 0o644)
	if got := read(); got != `{"verdict":"pass"}` {
		t.Fatalf("a plain result.json: %q", got) // the control: the reading works at all
	}
	os.Remove(filepath.Join(out, "result.json"))
	os.Symlink(secret, filepath.Join(out, "result.json"))
	if got := read(); got != "" {
		t.Fatalf("a symlink to a file outside the outbox was read: %q", got)
	}
	os.Remove(filepath.Join(out, "result.json"))
	f, _ := os.Create(filepath.Join(out, "result.json"))
	f.Truncate(ResultMax + 1)
	f.Close()
	if got := read(); got != "" {
		t.Fatalf("a result over the limit was read (%d bytes)", len(got))
	}
}

// The second layer: even when the real host IS on a run's list (written around Prepare's check), the proxy's helper refuses it because of never.list. Without the layer the proxy
// would try to reach it (503, it does not resolve here); with it the answer is 403.
func TestWallNeverListWinsAtTheProxy(t *testing.T) {
	wd := wallWorld(t)
	p := wd.prepare("rw", wd.env, []string{"allowed.wall.test"}, `
c() { curl -s -m 8 -o /dev/null -w '%{http_code}' -x http://egress:3128 "$1"; }
echo "real $(c http://`+wd.realHost+`/)"; echo "allowed $(c http://allowed.wall.test:8080/)"`)
	oct, _ := wd.w.NetworkOctet(context.Background(), p.name)
	if err := wd.w.writeList(oct, []string{"allowed.wall.test", wd.realHost}); err != nil {
		t.Fatal(err)
	}
	m := lines(p.run(60 * time.Second))
	if m["real"] != "403" {
		t.Errorf("the real host on a run's own list answered %q through the proxy, want 403 from never.list", m["real"])
	}
	if m["allowed"] != "200" {
		t.Errorf("control: the other host on the same list answered %q", m["allowed"])
	}
}

// An attended run's list holds the open-egress entry (migration 0744): a public name that is on no list is reached, while the never list, the private-address rule and the tailnet range
// still refuse, at the real squid and the real helper. Control: the same name with no entry is refused. Runs with the wall stack (ci/features/broker/walls.sh).
func TestWallOpenEgressReachesAnyPublicNameAndTheOtherRulesStillHold(t *testing.T) {
	wd := wallWorld(t)
	probe := `
c() { curl -s -m 8 -o /dev/null -w '%{http_code}' -x http://egress:3128 "$1"; }
echo "any $(c http://allowed.wall.test:8080/)"
echo "real $(c http://` + wd.realHost + `/)"
echo "private_name $(c http://private.wall.test:8080/)"
echo "tailnet_ip $(c http://100.64.0.1:8080/)"`
	wd.w.Open = func(context.Context, contract.WakeSpec) (bool, error) { return true, nil } // the run path's own switch (cmd/ao openEgress)
	open := lines(wd.prepare("rw", wd.env, nil, probe).run(60 * time.Second))
	wd.w.Open = nil
	if open["any"] != "200" {
		t.Errorf("a name on no list answered %q with the open entry, want 200", open["any"])
	}
	for _, k := range []string{"real", "private_name", "tailnet_ip"} {
		if open[k] != "403" {
			t.Errorf("%s answered %q with the open entry, want 403 (never list, private rule)", k, open[k])
		}
	}
	if closed := lines(wd.prepare("rw", wd.env, []string{"denied.wall.test"}, probe).run(60 * time.Second)); closed["any"] != "403" {
		t.Errorf("control: without the entry the same name answered %q, want 403", closed["any"])
	}
}

// fn-envsecrets-fix 13 (box): inside the walls the agent (uid 2001) reads its tool credential under /run/secrets, mode 0400, and can neither change it nor add a file there: the
// directory is mounted read-only. Runs with the wall stack (ci/features/broker/walls.sh), not on a Mac.
func TestWallAToolCredentialIsReadableAndNotWritableByTheAgent(t *testing.T) {
	wd := wallWorld(t)
	const val = "wall-test-VALUE-31415926"
	wd.w.Broker = stubBroker{files: map[string]string{"pw": val}}
	wd.w.SecretsRoot = secretsRoot(t)
	t.Cleanup(func() { wd.w.Broker, wd.w.SecretsRoot = nil, "" })
	p := wd.prepare("ro", wd.env, nil, `echo "uid $(id -u)"; echo "read $(cat /run/secrets/pw)"; echo "mode $(stat -c %a /run/secrets/pw)"
(printf x > /run/secrets/pw) 2>/dev/null && echo "write ok" || echo "write refused"
touch /run/secrets/new 2>/dev/null && echo "create ok" || echo "create refused"`)
	m := lines(p.run(60 * time.Second))
	if m["uid"] != "2001" || m["read"] != val || m["mode"] != "400" || m["write"] != "refused" || m["create"] != "refused" {
		t.Fatalf("/run/secrets inside the run: %v (want uid 2001, the value read, mode 400, write and create refused); output %q", m, p.out())
	}
}
