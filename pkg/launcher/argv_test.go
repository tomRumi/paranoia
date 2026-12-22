package launcher

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func base() RunSpec {
	return RunSpec{Name: "ao-card-x-p1-n1-g0-a1", RunKey: "x/p1", Instance: "ci", Image: "localhost/img@sha256:" + strings.Repeat("a", 64), Harness: "/h/fake", Verb: "start", Arg: "/inbox/msg.json",
		Mode: "ro", Project: "demo", Card: "DEMO-1", Agent: "engineer", Dir: "/r/x", Network: "aonet-x", Proxy: "http://egress:3128",
		Limits: Limits{Memory: "512m", CPUs: "1", Pids: 128}}
}

func args(t *testing.T, s RunSpec) []string {
	a, err := PodmanArgs([]string{"run", "-d"}, s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func has(a []string, pair ...string) bool {
	for i := 0; i+len(pair) <= len(a); i++ {
		if reflect.DeepEqual(a[i:i+len(pair)], pair) {
			return true
		}
	}
	return false
}

// The flags of design 6.2, every one of them: a flag that disappears is a wall that disappears.
func TestEveryWallFlagIsThere(t *testing.T) {
	a := args(t, base())
	for _, want := range [][]string{
		{"--read-only"}, {"--read-only-tmpfs=false"}, {"--cap-drop", "ALL"}, {"--security-opt", "no-new-privileges"},
		{"--userns", "keep-id:uid=2001,gid=2001"}, {"--user", "2001:2001"}, {"--pids-limit", "128"}, {"--memory", "512m"}, {"--memory-swap", "512m"}, {"--cpus", "1"},
		{"--network", "aonet-x"}, {"-e", "HTTPS_PROXY=http://egress:3128"}, {"-e", "HTTP_PROXY=http://egress:3128"}, {"-e", "NO_PROXY=127.0.0.1,localhost"},
		{"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=512m"}, {"--tmpfs", "/home/agent:rw,nosuid,nodev,size=256m,mode=700,U"},
		{"-v", "/r/x/work:/work:ro"}, {"-v", "/r/x/state:/state:rw"}, {"-v", "/r/x/inbox:/inbox:ro"}, {"-v", "/r/x/config:/config:ro"}, {"-v", "/h/fake:/opt/harness:ro"},
		{"--label", "ao.instance=ci"}, {"--label", "ao.run=x/p1"}, {"-e", "FACTORY_MODE=ro"},
	} {
		if !has(a, want...) {
			t.Errorf("missing %v in %v", want, a)
		}
	}
	if !reflect.DeepEqual(a[len(a)-3:], []string{"/opt/harness/run", "start", "/inbox/msg.json"}) {
		t.Errorf("the command is not the harness entry: %v", a[len(a)-3:])
	}
	for _, bad := range []string{"--privileged", "--cap-add", "--network=host", "--net=host", "host", "--pid", "--ipc", "--device"} {
		for _, x := range a {
			if x == bad {
				t.Errorf("argv has %s", bad)
			}
		}
	}
}

// S3 test 2: ro and rw argv differ in exactly two places, the mode variable and the /work flag.
func TestRoAndRwDifferInTwoLinesOnly(t *testing.T) {
	ro, rw := base(), base()
	rw.Mode = "rw"
	a, b := args(t, ro), args(t, rw)
	if len(a) != len(b) {
		t.Fatalf("different lengths %d %d", len(a), len(b))
	}
	var diff []string
	for i := range a {
		if a[i] != b[i] {
			diff = append(diff, a[i]+" -> "+b[i])
		}
	}
	want := []string{"FACTORY_MODE=ro -> FACTORY_MODE=rw", "/r/x/work:/work:ro -> /r/x/work:/work:rw"}
	if !reflect.DeepEqual(diff, want) {
		t.Fatalf("ro and rw differ in %v, want %v", diff, want)
	}
}

func TestPureAndDeterministic(t *testing.T) {
	h := func() string { return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(args(t, base()), "\x00")))) }
	first := h()
	for i := 0; i < 5; i++ {
		if h() != first {
			t.Fatal("the same input gave a different argv")
		}
	}
}

// A secret VALUE is never in the argv: only its name, and the value is handed to the podman client through its environment.
func TestSecretsAreNamesOnly(t *testing.T) {
	s := base()
	s.SecretEnv = []string{"PROVIDER_API_KEY"}
	a := args(t, s)
	if !has(a, "-e", "PROVIDER_API_KEY") {
		t.Fatalf("the secret variable is not passed by name: %v", a)
	}
	for _, x := range a {
		if strings.Contains(x, "PROVIDER_API_KEY=") {
			t.Fatalf("a value form on the argv: %s", x)
		}
	}
	s.SecretEnv = []string{"BAD NAME=x"}
	if _, err := PodmanArgs([]string{"run"}, s); err == nil {
		t.Fatal("a secret name that carries a value was accepted")
	}
}

func TestRefusals(t *testing.T) {
	for name, mut := range map[string]func(*RunSpec){
		"mode":             func(s *RunSpec) { s.Mode = "root" },
		"unpinned image":   func(s *RunSpec) { s.Image = "localhost/img:latest" },
		"no network":       func(s *RunSpec) { s.Network = "" },
		"bad name":         func(s *RunSpec) { s.Name = "a b" },
		"memory":           func(s *RunSpec) { s.Limits.Memory = "lots" },
		"pids":             func(s *RunSpec) { s.Limits.Pids = 0 },
		"cpus":             func(s *RunSpec) { s.Limits.CPUs = "-1" },
		"network no proxy": func(s *RunSpec) { s.Proxy = "" },
		"brainstorm net":   func(s *RunSpec) { s.Mode = "brainstorm" },
		"env":              func(s *RunSpec) { s.Env = []string{"noequals"} },
	} {
		s := base()
		mut(&s)
		if _, err := PodmanArgs([]string{"run"}, s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBrainstormIsReadOnlyOnNoNetwork(t *testing.T) {
	s := base()
	s.Mode, s.Network, s.Proxy = "brainstorm", "none", ""
	a := args(t, s)
	if !has(a, "--network", "none") || !has(a, "-v", "/r/x/work:/work:ro") {
		t.Fatalf("brainstorm is not read-only on no network: %v", a)
	}
	for _, x := range a {
		if strings.HasPrefix(x, "HTTP") {
			t.Fatalf("a proxy variable on a run with no network: %s", x)
		}
	}
}

func TestOptionalMounts(t *testing.T) {
	s := base()
	s.SocketDir, s.SecretsDir, s.SeccompProfile, s.Limits.Shm = "/r/x/sock", "/t/sec", "/p/browser.json", "64m"
	s.Skills = []SkillMount{{Name: "greet", HostDir: "/s/exp/greet"}}
	a := args(t, s)
	for _, want := range [][]string{{"-v", "/r/x/sock:/run/factory:rw"}, {"-v", "/t/sec:/run/secrets:ro"}, {"-v", "/s/exp/greet:/skills/greet:ro"}, {"--security-opt", "seccomp=/p/browser.json"}, {"--shm-size", "64m"}} {
		if !has(a, want...) {
			t.Errorf("missing %v", want)
		}
	}
	if has(args(t, base()), "--shm-size") {
		t.Error("shm-size without a request")
	}
}

// The agent's /work and /state come from its own directory for the card, the rest from the run's: the two can be told apart in the argv.
func TestWorkAndStateMountFromTheWorkspace(t *testing.T) {
	s := base()
	s.Mode, s.Dir, s.WorkDir = "rw", "/runs/r1", "/runs/ws-card-engineer"
	got := strings.Join(args(t, s), " ")
	for _, want := range []string{"/runs/ws-card-engineer/work:/work:rw", "/runs/ws-card-engineer/state:/state:rw", "/runs/r1/outbox:/outbox:rw", "/runs/r1/inbox:/inbox:ro", "/runs/r1/config:/config:ro"} {
		if !strings.Contains(got, want) {
			t.Errorf("argv lacks %s", want)
		}
	}
}

// Each skill of the run is its own read-only mount at /skills/<name> (design v3 M4 §6.1), in the plan's order; /skills-new (read-write) only when the run was given a clone: an
// agent without skill_write has no writable path to the skills. A spec a mount cannot carry is refused, never mounted in part.
func TestSkillsMountOneEachReadOnlyAndTheCloneOnlyWhenGiven(t *testing.T) {
	base := RunSpec{Name: "r1", RunKey: "k", Instance: "ci", Image: "x@sha256:abc", Harness: "/h", Verb: "start", Mode: "ro", Dir: "/d", Network: "none", Limits: Limits{Memory: "64m", CPUs: "1", Pids: 8}}
	two := []SkillMount{{Name: "greet", HostDir: "/srv/skills/export/abc/greet"}, {Name: "audit", HostDir: "/srv/skills/export/team/def/audit"}}
	for _, c := range []struct {
		name   string
		skills []SkillMount
		write  string
		want   []string // the skill and clone mounts of the argv, in order
		refuse bool
	}{
		{"none given: nothing under /skills", nil, "", nil, false},
		{"two sources, one mount each, read-only", two, "", []string{"/srv/skills/export/abc/greet:/skills/greet:ro", "/srv/skills/export/team/def/audit:/skills/audit:ro"}, false},
		{"the clone beside them, read-write", two[:1], "/runs/r1/skills-new", []string{"/srv/skills/export/abc/greet:/skills/greet:ro", "/runs/r1/skills-new:/skills-new:rw"}, false},
		{"one name twice", []SkillMount{two[0], two[0]}, "", nil, true},
		{"a name that is a path", []SkillMount{{Name: "../etc", HostDir: "/x"}}, "", nil, true},
		{"a relative folder", []SkillMount{{Name: "greet", HostDir: "x/greet"}}, "", nil, true},
		{"a folder with a mount separator", []SkillMount{{Name: "greet", HostDir: "/x:/etc"}}, "", nil, true},
	} {
		s := base
		s.Skills, s.SkillsNewDir = c.skills, c.write
		a, err := PodmanArgs([]string{"run", "-d"}, s)
		if c.refuse {
			if err == nil {
				t.Errorf("%s: accepted: %v", c.name, a)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for i := 0; i+1 < len(a); i++ {
			if a[i] == "-v" && strings.Contains(a[i+1], ":/skills") {
				got = append(got, a[i+1])
			}
		}
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s:\n got %v\nwant %v", c.name, got, c.want)
		}
	}
}

// Slice 10: a read-only run (the researcher's) can write only in its own scratch: its /state and /outbox (its own directories), the broker's socket directory, and the tmpfs of /tmp and
// the home directory. /work, the inbox, config, harness and skills are read-only, there is no /skills-new and no secrets directory unless the run was given one, and the root file system is
// read-only. Nothing else of the box is mounted at all.
func TestAReadOnlyRunWritesOnlyItsOwnScratch(t *testing.T) {
	s := base()
	s.Mode, s.Dir, s.WorkDir, s.SocketDir = "ro", "/runs/r1", "/runs/ws-research-1", "/runs/r1/sock"
	s.Skills = []SkillMount{{Name: "greet", HostDir: "/s/exp/greet"}}
	a := args(t, s)
	var rw, ro []string
	for i, x := range a {
		if x == "-v" && i+1 < len(a) {
			if strings.HasSuffix(a[i+1], ":rw") {
				rw = append(rw, a[i+1])
			} else {
				ro = append(ro, a[i+1])
			}
		}
	}
	wantRW := []string{"/runs/ws-research-1/state:/state:rw", "/runs/r1/outbox:/outbox:rw", "/runs/r1/sock:/run/factory:rw"}
	if !reflect.DeepEqual(rw, wantRW) {
		t.Errorf("the writable mounts of a read-only run: %v, want %v", rw, wantRW)
	}
	for _, want := range []string{"/runs/ws-research-1/work:/work:ro", "/runs/r1/inbox:/inbox:ro", "/runs/r1/config:/config:ro", "/s/exp/greet:/skills/greet:ro"} {
		if !slicesHas(ro, want) {
			t.Errorf("the read-only mounts lack %s: %v", want, ro)
		}
	}
	for _, x := range a {
		if strings.Contains(x, "/skills-new") {
			t.Errorf("a run with no skill clone has %s", x)
		}
	}
	if !has(a, "--read-only") {
		t.Error("the root file system of a run is not read-only")
	}
	for i, x := range a {
		if x == "--tmpfs" && !strings.HasPrefix(a[i+1], "/tmp:") && !strings.HasPrefix(a[i+1], "/home/agent:") {
			t.Errorf("a tmpfs beyond /tmp and the home directory: %s", a[i+1])
		}
	}
}

func slicesHas(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
