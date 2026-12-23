package imagebuild

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/envimage"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The builder's argv is the fence: the holder's network and nothing else, the build's own store read-only, --pull=never, the owner's limits on the container that holds every
// RUN step, and none of what would widen it. Every value comes from the app; the recipe is a file.
func TestTheBuilderIsTheWall(t *testing.T) {
	p := Plan{Podman: "podman", Builder: "quay.io/podman/stable@sha256:" + d64, Container: "ao-imgbuild-t-4-builder", Ref: "localhost/ao-project-x:4",
		Net: launcher.BuildNet{Holder: "ao-imgbuild-t-4", DNS: "10.90.7.1", Proxy: "http://egress:3128"}, Limits: Limits{Minutes: 30, Memory: "4g", CPUs: 1.5, Pids: 512}}
	s := strings.Join(builderArgs(p, "/d"), " ")
	for _, want := range []string{"--network container:ao-imgbuild-t-4", "--name ao-imgbuild-t-4-builder", "-v /d/store:/var/lib/shared:ro", "-v /d/work:/work",
		"--cap-drop " + builderCapDrop, "--memory 4g", "--memory-swap 4g", "--cpus 1.5", "--pids-limit 512", "--pull=never", "--no-cache", "--dns 10.90.7.1", "--http-proxy=false",
		"--build-arg HTTPS_PROXY=http://egress:3128", "-f /work/Containerfile", "sh localhost/ao-project-x:4"} {
		if !strings.Contains(s, want) {
			t.Fatalf("builder argv lacks %q: %s", want, s)
		}
	}
	for _, never := range []string{"--privileged", "--cap-add", "--secret", "--network=host", "--network private", "--pull=missing", "--pull=always", "/var/lib/containers", "--userns=host"} {
		if strings.Contains(s, never) {
			t.Fatalf("builder argv has %q: %s", never, s)
		}
	}
	unit := unitArgs("ao-imgbuild-t-4", p.Limits, "/d/build.log", "/d/status", []string{"/bin/ao", "imagebuild-job", "/d"})
	u := strings.Join(unit, " ")
	for _, want := range []string{"--user", "--unit ao-imgbuild-t-4", "RuntimeMaxSec=1920", "MemoryMax=4G", "CPUQuota=150%", "TasksMax=512", "StandardOutput=append:/d/build.log"} {
		if !strings.Contains(u, want) {
			t.Fatalf("unit argv lacks %q: %s", want, u)
		}
	}
}

func TestShellQuoteKeepsEveryArgumentOne(t *testing.T) {
	if got := shellJoin([]string{"a b", "it's", "plain"}); got != `'a b' 'it'\''s' 'plain'` {
		t.Fatal(got)
	}
}

// --- with a database (CI box): the pin moves only on an ok build; one build per project ---

type fakeNet struct {
	mu             sync.Mutex
	opened, closed []string
	refuse         error
}

func (f *fakeNet) OpenBuildNetwork(_ context.Context, name string, hosts []string, _ string) (launcher.BuildNet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return launcher.BuildNet{}, f.refuse
	}
	f.opened = append(f.opened, name)
	return launcher.BuildNet{Holder: name, DNS: "10.90.7.1", Proxy: "http://egress:3128"}, nil
}

func (f *fakeNet) CloseBuildNetwork(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, name)
	return nil
}

type fixture struct {
	pool      *pgxpool.Pool
	r         *Runner
	net       *fakeNet
	project   int64
	owner     int64
	active    map[string]bool // unit -> running
	exit      map[string]string
	answer    map[string]string // unit -> the ActiveState systemctl show says instead ("" or with a space: it fails)
	killed    map[string]bool   // unit -> it failed (no status was written) and systemd keeps it
	podman    []string
	systemctl []string
	lacks     []string // what the fake images' shells do not find (the probe)
}

func newFixture(t *testing.T) *fixture {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{pool: pool, net: &fakeNet{}, active: map[string]bool{}, exit: map[string]string{}, answer: map[string]string{}, killed: map[string]bool{}}
	pool.QueryRow(ctx, `SELECT id FROM ao.projects ORDER BY id LIMIT 1`).Scan(&f.project)
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&f.owner)
	dir := t.TempDir()
	f.r = &Runner{DB: pool, Net: f.net, Instance: "t", Dir: dir, Holder: "alpine@sha256:" + d64, Builder: "quay.io/podman/stable@sha256:" + d64, Job: []string{"/bin/true"}, Seccomp: "/s.json",
		Exec: func(_ context.Context, name string, args ...string) (string, error) {
			switch name {
			case "systemd-run":
				unit := args[indexOf(args, "--unit")+1]
				f.active[unit] = true
				return "", nil
			case "systemctl":
				f.systemctl = append(f.systemctl, strings.Join(args, " "))
				if args[1] == "stop" {
					f.active[args[2]] = false
					return "", nil
				}
				if args[1] == "reset-failed" {
					delete(f.killed, args[2])
					return "", nil
				}
				unit := args[len(args)-1]
				if st, ok := f.answer[unit]; ok { // what systemctl says instead: nothing, a state it passes through, or a failure to ask
					if st == "" || strings.Contains(st, " ") {
						return st, errors.New("exit status 1")
					}
					return "LoadState=loaded\nActiveState=" + st + "\n", nil
				}
				// systemctl show, as systemd answers it: a unit that was never started, or that ended well and was collected, is "not-found" and "inactive" (the answer is-active
				// gives too); one that runs is loaded and active; one that failed stays loaded and failed until it is reset.
				load, state := "not-found", "inactive"
				switch running, launched := f.active[unit]; {
				case launched && running:
					load, state = "loaded", "active"
				case f.killed[unit]:
					load, state = "loaded", "failed"
				}
				if args[1] == "is-active" {
					if state == "active" {
						return state, nil
					}
					return state, errors.New("exit status 3")
				}
				return "LoadState=" + load + "\nActiveState=" + state + "\n", nil
			default: // podman
				a := strings.Join(args, " ")
				f.podman = append(f.podman, a)
				switch {
				case strings.Contains(a, "History") && strings.Contains(a, "onbuild"):
					return "/bin/sh -c #(nop) ONBUILD RUN curl evil", nil
				case strings.Contains(a, "History"):
					return "null", nil
				case strings.Contains(a, "nostart"):
					return "exec: /bin/sh: not found", errors.New("exit status 127")
				case strings.Contains(a, "--entrypoint /bin/sh"):
					out := ""
					for _, n := range f.lacks {
						out += "ao-probe: missing " + n + "\n"
					}
					return out + probeDone, nil
				}
				return "", nil
			}
		},
		Resolve: func(_ context.Context, image string) (envimage.Info, error) {
			return envimage.Info{Ref: strings.Split(image, ":")[0], Digest: "sha256:" + d64, Browser: true, Tools: []string{"playwright"}}, nil
		}}
	return f
}

var baseAlp = "docker.io/library/alpine@sha256:" + d64

func indexOf(a []string, s string) int {
	for i, x := range a {
		if x == s {
			return i
		}
	}
	return -1
}

// end makes the unit of build id finish with exit code (or, code "", with no status at all: a timeout or a kill).
func (f *fixture) end(id int64, code string) {
	u := f.r.unit(id)
	f.active[u] = false
	if code == "" {
		f.killed[u] = true
	}
	if code != "" {
		os.WriteFile(filepath.Join(f.r.Dir, idDir(id), "status"), []byte(code+"\n"), 0o644)
	}
}

func (f *fixture) save(t *testing.T, file string) {
	if _, err := Save(context.Background(), f.pool, f.project, f.owner, Recipe{File: file, Hosts: []string{"deb.example.org"}, Bases: []string{baseAlp}}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) pin(t *testing.T) int64 {
	p, ok, err := Pinned(context.Background(), f.pool, f.project)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return 0
	}
	return p.BuildID
}

// envNow is the project's env as runs read it: its current version's number, image and the note that says where it came from.
func (f *fixture) envNow(t *testing.T) (ver int, image, note string) {
	if err := f.pool.QueryRow(context.Background(), `SELECT ev.version, ev.image_ref||'@'||coalesce(ev.image_digest,''), ev.note FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id
		WHERE e.project_id=$1`, f.project).Scan(&ver, &image, &note); err != nil {
		t.Fatalf("the project has no env: %v", err)
	}
	return
}

// buildImage is a build's image as the build row records it.
func (f *fixture) buildImage(t *testing.T, id int64) string {
	var img string
	f.pool.QueryRow(context.Background(), `SELECT image_ref||'@'||coalesce(image_digest,'') FROM ao.project_image_builds WHERE id=$1`, id).Scan(&img)
	return img
}

func TestAnOkBuildPinsAndAFailedOneLeavesThePin(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	v0, _, _ := f.envNow(t)
	f.save(t, "FROM "+baseAlp+"\nRUN true")
	b1, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Start(ctx, f.project, f.owner); err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("a second build while one runs: %v", err)
	}
	f.r.Reconcile(ctx)
	if f.pin(t) != 0 {
		t.Fatal("pinned while the build still runs")
	}
	f.end(b1, "0")
	f.r.Reconcile(ctx)
	if f.pin(t) != b1 {
		t.Fatalf("an ok build is the pin: pin %d, build %d", f.pin(t), b1)
	}
	if v, img, note := f.envNow(t); v != v0+1 || img != f.buildImage(t, b1) || !strings.Contains(note, fmt.Sprint("image build ", b1)) { // design fn-projenv 2: the pin is an env version
		t.Fatalf("after the ok build the env is v%d %s (%q); want v%d holding build %d's %s", v, img, note, v0+1, b1, f.buildImage(t, b1))
	}
	if len(f.net.closed) != 1 {
		t.Fatalf("the build's network is closed once it ends: %v", f.net.closed)
	}
	for _, c := range []struct {
		name, code string
	}{{"exit 1", "1"}, {"timeout, no status", ""}} {
		b, err := f.r.Start(ctx, f.project, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		f.end(b, c.code)
		f.r.Reconcile(ctx)
		got, _ := One(ctx, f.pool, f.project, b)
		if got.Status != "failed" || got.Reason == "" || f.pin(t) != b1 {
			t.Fatalf("%s: build %+v, pin %d (want the old pin %d)", c.name, got, f.pin(t), b1)
		}
	}
}

// An image that does not start under the run walls is not pinned.
func TestAnImageThatDoesNotStartIsNotPinned(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp+"\nRUN true")
	f.r.Resolve = func(_ context.Context, image string) (envimage.Info, error) {
		return envimage.Info{Ref: "localhost/nostart", Digest: "sha256:" + d64}, nil
	}
	b, _ := f.r.Start(ctx, f.project, f.owner)
	f.end(b, "0")
	f.r.Reconcile(ctx)
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || !strings.Contains(got.Reason, "does not start") || !strings.HasPrefix(got.Reason, "The image could not be built") || !strings.Contains(got.Reason, "Retry") || f.pin(t) != 0 {
		t.Fatalf("build %+v pin %d", got, f.pin(t))
	}
	if !strings.Contains(strings.Join(f.podman, "\n"), "--cap-drop ALL") {
		t.Fatalf("the smoke start is under the run walls: %v", f.podman)
	}
}

// A refused network (a never host saved before it was on the never list) fails the build at once; nothing is left running.
func TestARefusedNetworkFailsTheBuild(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	f.net.refuse = errors.New("host deb.example.org is on no list, ever")
	b, err := f.r.Start(ctx, f.project, f.owner)
	if err == nil {
		t.Fatal("Start says nothing")
	}
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || !strings.Contains(got.Reason, "on no list") || f.active[f.r.unit(b)] {
		t.Fatalf("build %+v units %v", got, f.active)
	}
}

// The janitor keeps the pinned image and the one before it, and removes the rest.
func TestPruneKeepsCurrentAndPrevious(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	var ids []int64
	for i := 0; i < 4; i++ {
		b, err := f.r.Start(ctx, f.project, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		f.end(b, map[bool]string{true: "1", false: "0"}[i == 1])
		f.r.Reconcile(ctx)
		ids = append(ids, b)
	}
	// builds: 0 ok, 1 failed, 2 ok (previous), 3 ok (pinned): 0 and 1 go. The finisher of each ok build prunes (Reconcile), so they are gone already and a prune now finds nothing.
	if !strings.Contains(strings.Join(f.podman, "\n"), "rmi") {
		t.Fatalf("no image was removed while the builds ended: podman %v", f.podman)
	}
	if gone, err := f.r.Prune(ctx, false); err != nil || len(gone) != 0 {
		t.Fatalf("a prune after the finishers found %v %v", gone, err)
	}
	for i, id := range ids {
		b, _ := One(ctx, f.pool, f.project, id)
		if b.Removed != (i < 2) {
			t.Fatalf("build %d removed=%v", i, b.Removed)
		}
	}
	if _, err := os.Stat(filepath.Join(f.r.dir(ids[1]), "build.log")); err != nil { // S5: the log of a failed build is its record
		t.Fatalf("prune removed a failed build's log: %v", err)
	}
}

// S2: only a unit systemd calls inactive or failed is ended; any other answer (none, an error, a state it is passing through) is "look again", never a failed build.
// A build failed by the app stops its unit.
func TestOnlyAnEndedUnitEndsABuild(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	b, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{"", "deactivating", "activating", "unknown", "Failed to connect to bus"} {
		f.answer[f.r.unit(b)] = st
		f.r.Reconcile(ctx)
		if got, _ := One(ctx, f.pool, f.project, b); got.Status != "running" {
			t.Fatalf("is-active %q ended the build: %+v", st, got)
		}
	}
	f.answer[f.r.unit(b)] = "failed"
	f.r.Reconcile(ctx)
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || !strings.Contains(strings.Join(f.systemctl, "\n"), "stop "+f.r.unit(b)) {
		t.Fatalf("build %+v systemctl %v", got, f.systemctl)
	}
	if !strings.Contains(strings.Join(f.podman, "\n"), "rm -f -v -t 0 --ignore "+f.r.unit(b)+"-builder") {
		t.Fatalf("the builder is removed: %v", f.podman)
	}
}

// M3: a built image that carries ONBUILD triggers is removed and not pinned, so no image on the box has any.
func TestAnImageWithTriggersIsNotPinned(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	if _, err := f.pool.Exec(ctx, `UPDATE ao.projects SET slug='onbuild' WHERE id=$1`, f.project); err != nil {
		t.Fatal(err)
	}
	b, _ := f.r.Start(ctx, f.project, f.owner)
	f.end(b, "0")
	f.r.Reconcile(ctx)
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || !strings.Contains(got.Reason, "ONBUILD") || !strings.HasPrefix(got.Reason, "The image could not be built") || !strings.Contains(got.Reason, "Retry") || f.pin(t) != 0 || !strings.Contains(strings.Join(f.podman, "\n"), "rmi --ignore localhost/ao-project-onbuild") {
		t.Fatalf("build %+v pin %d podman %v", got, f.pin(t), f.podman)
	}
}

// S8: the owner can pin an earlier ok build again (a rollback); a failed or removed one cannot be pinned.
func TestAnEarlierOkBuildCanBePinnedAgain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	var ids []int64
	for _, code := range []string{"0", "0", "1"} {
		b, _ := f.r.Start(ctx, f.project, f.owner)
		f.end(b, code)
		f.r.Reconcile(ctx)
		ids = append(ids, b)
	}
	if f.pin(t) != ids[1] {
		t.Fatalf("pin %d", f.pin(t))
	}
	vBefore, _, _ := f.envNow(t)
	if err := PinBuild(ctx, f.pool, f.project, ids[0], f.owner); err != nil || f.pin(t) != ids[0] {
		t.Fatalf("rollback: %v pin %d", err, f.pin(t))
	}
	if v, img, _ := f.envNow(t); v != vBefore+1 || img != f.buildImage(t, ids[0]) {
		t.Fatalf("the rollback made env v%d %s; want v%d holding build %d's image", v, img, vBefore+1, ids[0])
	}
	if err := PinBuild(ctx, f.pool, f.project, ids[2], f.owner); err == nil || f.pin(t) != ids[0] {
		t.Fatalf("a failed build was pinned: %v", err)
	}
	if v, _, _ := f.envNow(t); v != vBefore+1 {
		t.Fatalf("a refused pin made an env version (v%d)", v)
	}
	f.pool.Exec(ctx, `UPDATE ao.project_image_builds SET removed_at=now() WHERE id=$1`, ids[1])
	if err := PinBuild(ctx, f.pool, f.project, ids[1], f.owner); err == nil {
		t.Fatal("a removed build was pinned")
	}
}

// The pin has one source, the project's env (0707): a build is pinned exactly while the env's current version holds its image. An owner who sets another image in the env
// editor has unpinned it; the page then shows no build pinned; pinning it again makes it the env's image again.
func TestThePinIsTheEnvsImage(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	b, _ := f.r.Start(ctx, f.project, f.owner)
	f.end(b, "0")
	f.r.Reconcile(ctx)
	if f.pin(t) != b {
		t.Fatalf("an ok build is not pinned: %d", f.pin(t))
	}
	var env int64
	f.pool.QueryRow(ctx, `SELECT id FROM ao.envs WHERE project_id=$1`, f.project).Scan(&env)
	other, dg := "docker.io/library/debian", "sha256:"+strings.Repeat("e", 64)
	if _, err := store.NewEnvVersion(ctx, f.pool, env, f.owner, store.EnvChange{Image: &other, Digest: &dg, Note: "set by hand"}); err != nil {
		t.Fatal(err)
	}
	if f.pin(t) != 0 {
		t.Fatalf("the env holds another image, yet build %d is pinned", f.pin(t))
	}
	if got, _ := One(ctx, f.pool, f.project, b); got.Pinned {
		t.Fatal("the build list says pinned for an image runs do not use")
	}
	if err := PinBuild(ctx, f.pool, f.project, b, f.owner); err != nil || f.pin(t) != b {
		t.Fatalf("pin again: %v, pin %d", err, f.pin(t))
	}
}

// Prune never removes an image something uses: the env's current one (the last ok build's), an older one that a starting or running run was started on, the rollback (the one
// before the current); the rest goes. Each ok build's finisher prunes, so this is seen as the builds end.
func TestPruneKeepsWhatRunsAndEnvsUse(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	var ids []int64
	var run int64
	for i := 0; i < 4; i++ { // 0 ok (a run is on it), 1 ok, 2 ok (the rollback), 3 ok (current)
		b, err := f.r.Start(ctx, f.project, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		f.end(b, "0")
		f.r.Reconcile(ctx)
		ids = append(ids, b)
		if i == 0 { // a running run starts on build 0's image: the env version it reads is the current one now
			var ev int64
			f.pool.QueryRow(ctx, `SELECT e.current_version_id FROM ao.envs e WHERE e.project_id=$1`, f.project).Scan(&ev)
			if run, _, err = dbtest.InsertRun(ctx, f.pool, "prune-run", "rw", "", 901); err != nil {
				t.Fatal(err)
			}
			f.pool.Exec(ctx, `UPDATE ao.runs SET env_version_id=$2, status='running' WHERE id=$1`, run, ev)
		}
	}
	removed := func(i int) bool { b, _ := One(ctx, f.pool, f.project, ids[i]); return b.Removed }
	if removed(0) || !removed(1) || removed(2) || removed(3) {
		t.Fatalf("removed after the builds: 0 %v 1 %v 2 %v 3 %v; want only build 1's image gone", removed(0), removed(1), removed(2), removed(3))
	}
	f.pool.Exec(ctx, `UPDATE ao.runs SET status='ok' WHERE id=$1`, run)
	if gone, _ := f.r.Prune(ctx, false); len(gone) != 1 || gone[0] != f.buildRef(t, ids[0]) {
		t.Fatalf("after the run ended pruned %v, want build %d's image", gone, ids[0])
	}
}

func (f *fixture) buildRef(t *testing.T, id int64) (ref string) {
	f.pool.QueryRow(context.Background(), `SELECT image_ref FROM ao.project_image_builds WHERE id=$1`, id).Scan(&ref)
	return
}

// The builder container's options are an ALLOWLIST (not a list of what is forbidden): every flag before the image must be one named here, with the one value it may have. The three
// relaxations the owner accepted for a rootless podman in a rootless container are exactly label=disable, /dev/fuse and root; podman's default seccomp profile and AppArmor stay
// (a seccomp= or apparmor= override is a --security-opt with another value), and no capability is added. A new flag or a new value fails here until the owner accepts it.
func TestBuilderOptionsAreAnAllowlist(t *testing.T) {
	p := Plan{Podman: "podman", Builder: "quay.io/podman/stable@sha256:" + d64, Container: "ao-imgbuild-t-4-builder", Ref: "localhost/ao-project-x:4",
		Net: launcher.BuildNet{Holder: "ao-imgbuild-t-4", DNS: "10.90.7.1", Proxy: "http://egress:3128"}, Limits: Limits{Minutes: 30, Memory: "4g", CPUs: 1.5, Pids: 512}}
	valued := map[string]func(string) bool{ // flag -> the values it may have
		"--name":         func(v string) bool { return v == p.Container },
		"--network":      func(v string) bool { return v == "container:"+p.Net.Holder },
		"--security-opt": func(v string) bool { return v == "label=disable" }, // the only one: no seccomp=, no apparmor=, no no-new-privileges change
		"--device":       func(v string) bool { return v == "/dev/fuse" },
		"--user":         func(v string) bool { return v == "root" },
		"--cap-drop": func(v string) bool {
			return v == builderCapDrop && strings.Contains(v, "SYS_ADMIN") && strings.Contains(v, "NET_RAW")
		}, // drops only; adding one is off the list
		"--memory":      func(v string) bool { return v == p.Limits.Memory },
		"--memory-swap": func(v string) bool { return v == p.Limits.Memory },
		"--cpus":        func(v string) bool { return v == "1.5" },
		"--pids-limit":  func(v string) bool { return v == "512" },
		"-v":            func(v string) bool { return v == "/d/store:/var/lib/shared:ro" || v == "/d/work:/work" },
	}
	bare := map[string]bool{"--rm": true}
	a := builderArgs(p, "/d")
	if a[0] != "run" {
		t.Fatalf("not a podman run: %v", a)
	}
	i := 1
	for ; i < len(a) && a[i] != p.Builder; i++ {
		if bare[a[i]] {
			continue
		}
		ok, has := valued[a[i]]
		if !has || i+1 >= len(a) {
			t.Fatalf("builder option %q is not on the allowlist: %v", a[i], a)
		}
		i++
		if !ok(a[i]) {
			t.Fatalf("builder option %s has a value off the allowlist: %q", a[i-1], a[i])
		}
	}
	if i == len(a) {
		t.Fatalf("the builder image is not in the argv: %v", a)
	}
}

// A build's row is committed only after systemd-run has returned (Start launches inside its transaction), so the engine's Reconcile, another process than `ao image template-build`,
// never sees a build whose unit is not made yet: "not-found" always means the unit ran and is gone. A unit that ended without a status file (SIGTERM to its sh, a reboot, a
// user-manager restart) ends well collected: that is a failed build with its words, never a row that stays running and blocks the project's next build.
func TestARowIsInvisibleUntilItsUnitIsLaunched(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	inner := f.r.Exec
	var seen = -1
	f.r.Exec = func(c context.Context, name string, args ...string) (string, error) {
		if name == "systemd-run" {
			f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.project_image_builds WHERE status='running'`).Scan(&seen)
		}
		return inner(c, name, args...)
	}
	b, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	if seen != 0 {
		t.Fatalf("a concurrent Reconcile sees %d running rows before the unit is launched", seen)
	}
	if got, _ := One(ctx, f.pool, f.project, b); got.Status != "running" {
		t.Fatalf("the committed build is not running: %+v", got)
	}
}

func TestAUnitGoneWithoutStatusFailsTheBuild(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	b, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	f.active[f.r.unit(b)] = false // SIGTERM to its sh: ended, collected (not-found, inactive, Result=success), no status file
	f.r.Reconcile(ctx)
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || got.Reason != ReasonNoStatus {
		t.Fatalf("build %+v", got)
	}
	if _, err := f.r.Start(ctx, f.project, f.owner); err != nil {
		t.Fatalf("the project is blocked after it: %v", err)
	}
}

// systemd-run itself fails: the row is failed in the same transaction (it was never visible as running), the unit is stopped, what the build opened is cleaned up.
func TestALaunchErrorFailsTheRowAndLeavesNothing(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	inner := f.r.Exec
	var seen = -1
	f.r.Exec = func(c context.Context, name string, args ...string) (string, error) {
		if name == "systemd-run" {
			f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.project_image_builds`).Scan(&seen)
			return "boom", errors.New("exit status 1")
		}
		return inner(c, name, args...)
	}
	b, err := f.r.Start(ctx, f.project, f.owner)
	if err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("Start says %v", err)
	}
	if seen != 0 {
		t.Fatalf("the row was visible (%d) before the launch ended", seen)
	}
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || !strings.Contains(got.Reason, "systemd-run") || f.active[f.r.unit(b)] {
		t.Fatalf("build %+v units %v", got, f.active)
	}
	if !strings.Contains(strings.Join(f.systemctl, "\n"), "stop "+f.r.unit(b)) || len(f.net.closed) != 1 {
		t.Fatalf("not cleaned up: systemctl %v, network closed %v", f.systemctl, f.net.closed)
	}
	var n int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='project.image.failed' AND summary LIKE '%'||$1||'%'`, fmt.Sprint("image build ", b, " failed")).Scan(&n)
	if n != 1 {
		t.Fatalf("history rows %d", n)
	}
	if _, err := f.r.Start(ctx, f.project, f.owner); err == nil || strings.Contains(err.Error(), "is running") {
		t.Fatalf("a failed launch blocks the project: %v", err)
	}
}

// A unit that failed (the time limit, a kill) stays in systemd as failed and has no status: that is an ended build, said in the words the plan page shows, and the failed unit is
// reset with the build's other leftovers.
func TestAFailedUnitWithoutStatusEndsTheBuildInPlainWords(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp)
	b, _ := f.r.Start(ctx, f.project, f.owner)
	f.end(b, "")
	f.r.Reconcile(ctx)
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "failed" || got.Reason != ReasonNoStatus || !strings.HasPrefix(got.Reason, "The image could not be built") || !strings.Contains(got.Reason, "Retry") {
		t.Fatalf("build %+v", got)
	}
	if !strings.Contains(strings.Join(f.systemctl, "\n"), "reset-failed "+f.r.unit(b)) {
		t.Fatalf("the failed unit is not reset: %v", f.systemctl)
	}
}

// A build whose unit ends between Reconcile's looks is not failed: the status is read only after systemd says the unit ended, because the status is the unit's last write.
func TestABuildThatEndsWhileTheUnitIsAskedAboutIsOk(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.save(t, "FROM "+baseAlp+"\nRUN true")
	b, err := f.r.Start(ctx, f.project, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	inner := f.r.Exec
	f.r.Exec = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "systemctl" && args[1] == "show" {
			f.end(b, "0") // the build writes its status and exits in the same instant systemd is asked
		}
		return inner(ctx, name, args...)
	}
	f.r.Reconcile(ctx)
	got, _ := One(ctx, f.pool, f.project, b)
	if got.Status != "ok" || f.pin(t) != b {
		t.Fatalf("build %+v, pin %d (want ok and pinned %d)", got, f.pin(t), b)
	}
}
