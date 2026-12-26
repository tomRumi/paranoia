package launcher

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/naive"
)

// Limits are the env version's resource limits (env_versions: memory, cpus, pids, shm).
type Limits struct {
	Memory string // "1g", "512m"
	CPUs   string // "1.5"
	Pids   int
	Shm    string // "" = podman's default; a browser env needs none (S8)
}

// SkillMount is one skill of a run: the folder of its source's export at the commit the run is given (HostDir), mounted read-only at /skills/<Name>.
type SkillMount struct{ Name, HostDir string }

// RunSpec is everything the argv of one container depends on. PodmanArgs is a PURE function of it (design 6.2): same input, same output, no clock, no environment, no
// file read. A secret value is never in a RunSpec: SecretEnv lists NAMES, and the values travel in the environment of the podman client (`-e NAME` without a value takes it
// from there), so no value is ever on an argv where `ps` shows it to every user (review F9, ci/gates/argv-secrets.sh).
type RunSpec struct {
	Name, RunKey, Instance string
	Image                  string // reference with digest
	Harness                string // host directory, mounted read-only at /opt/harness
	Verb                   string // start, deliver, ready ...
	Arg                    string // the verb's argument (path of the message inside the container)
	Mode                   string // ro, rw or brainstorm
	Project, Card, Agent   string
	Dir                    string // the run's own directory on the host: inbox outbox config
	WorkDir                string // the agent's directory for this card: work state. Empty: the run's own
	Network                string // the run's network, or "none"
	Proxy                  string // http://egress:3128; empty = no proxy variables
	Limits                 Limits
	SeccompProfile         string       // only for a browser env (S8)
	LookDir                string       // a run with no card: this host folder is /work, read-only whatever Mode says, in place of WorkDir's work
	SelfDir                string       // Paranoia's own release, mounted read-only at /paranoia
	SocketDir              string       // host directory of the run's broker socket, mounted at /run/factory
	SecretsDir             string       // a tmpfs directory of tool credentials, mounted read-only at /run/secrets
	Skills                 []SkillMount // the run's skills, one read-only mount each at /skills/<name> (design v3 M4 §6.1): exactly the plan's, nothing else of a source
	ScratchVolume          string       // a podman volume mounted read-write at /state in place of the host's state directory (the researcher's scratch); "" none
	SkillsNewDir           string       // a clone of the skills on the agent's own branch, mounted read-write at /skills-new: only for an agent with skill_write
	Env                    []string     // fixed non-secret "NAME=value" pairs
	SecretEnv              []string     // NAMES of variables whose values come from the podman client's environment
	Entry                  string       // the harness entry point inside the container; default /opt/harness/run
	Cache                  []CacheMount // the project's shared build cache, one overlay mount per folder
	CacheBase              int64        // the base under them, put on the container as the label ao.base
}

var (
	nameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	envNameR = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	sizeRe   = regexp.MustCompile(`^[0-9]+[kKmMgG]$`)
	cpusRe   = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	// skillNameRe is pkg/skills nameRe: the folder a skill is mounted at
	skillNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// PodmanArgs builds the argv (without the leading "podman") for `podman <sub> ...`, sub being "run -d" or "create". The flags are design 6.2's, from fl/envs.py:106-133 via
// S3's podman_args.py. ro and rw differ in the mode variable and the /work flag only (S3 test 2); both say
// how /work is mounted (workMode), which is ro in any mode for a run with a LookDir.
func PodmanArgs(sub []string, s RunSpec) ([]string, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	a := append([]string{}, sub...)
	a = append(a, "--name", s.Name, "--label", "ao.instance="+s.Instance, "--label", "ao.run="+s.RunKey)
	a = append(a, s.isolationFlags()...)
	a = append(a, s.limitFlags()...)
	a = append(a, "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=512m", "--tmpfs", "/home/agent:rw,nosuid,nodev,size=256m,mode=700,U", "--network", s.Network)
	a = append(a, s.envFlags()...)
	a = append(a, s.mountFlags()...)
	for _, c := range s.Cache {
		a = append(a, overlayFlag(c)...)
	}
	if len(s.Cache) > 0 {
		a = append(a, "--label", "ao.base="+strconv.FormatInt(s.CacheBase, 10))
	}
	entry := s.Entry
	if entry == "" {
		entry = "/opt/harness/run"
	}
	a = append(a, s.Image, entry, s.Verb)
	if s.Arg != "" {
		a = append(a, s.Arg)
	}
	return a, nil
}

// overlayFlag mounts one cache folder: the base is the lower layer, which podman never writes.
func overlayFlag(c CacheMount) []string {
	return []string{"-v", c.Base + ":" + c.Target + ":O,upperdir=" + c.Upper + ",workdir=" + c.Work}
}

// validate refuses a spec the walls cannot be built from: nothing is guessed or defaulted into a weaker wall.
func (s RunSpec) validate() error {
	if s.Mode != "ro" && s.Mode != "rw" && s.Mode != "brainstorm" {
		return fmt.Errorf("mode must be ro, rw or brainstorm, not %q", s.Mode)
	}
	if !nameRe.MatchString(s.Name) {
		return fmt.Errorf("container name %q is not usable", s.Name)
	}
	if s.Image == "" || !strings.Contains(s.Image, "@sha256:") {
		return fmt.Errorf("the image must be pinned by digest, got %q", s.Image)
	}
	if s.Dir == "" || s.Harness == "" || s.Verb == "" {
		return fmt.Errorf("dir, harness and verb are required")
	}
	if !sizeRe.MatchString(s.Limits.Memory) || !cpusRe.MatchString(s.Limits.CPUs) || s.Limits.Pids < 1 || (s.Limits.Shm != "" && !sizeRe.MatchString(s.Limits.Shm)) {
		return fmt.Errorf("limits are not usable: %+v", s.Limits)
	}
	if s.ScratchVolume != "" && !nameRe.MatchString(s.ScratchVolume) {
		return fmt.Errorf("scratch volume %q is not a volume name", s.ScratchVolume)
	}
	for _, c := range s.Cache {
		for _, p := range []string{c.Base, c.Target, c.Upper, c.Work} {
			if !filepath.IsAbs(p) || strings.ContainsAny(p, ":,") {
				return fmt.Errorf("the cache mount %q is not an absolute path a mount can carry", p)
			}
		}
	}
	if err := s.validateSkills(); err != nil {
		return err
	}
	for _, p := range []string{s.LookDir, s.SelfDir} {
		if p != "" && (!filepath.IsAbs(p) || strings.ContainsAny(p, ":,")) {
			return fmt.Errorf("the source folder %q is not an absolute path a mount can carry", p)
		}
	}
	return s.validateNetwork()
}

// validateSkills: each skill a plain name (it is a folder under /skills) given once, from an absolute host folder that a -v flag can carry as it is.
func (s RunSpec) validateSkills() error {
	seen := map[string]bool{}
	for _, m := range s.Skills {
		if !skillNameRe.MatchString(m.Name) || seen[m.Name] {
			return fmt.Errorf("skill %q cannot be mounted: not a skill name, or given twice", m.Name)
		}
		if !filepath.IsAbs(m.HostDir) || strings.ContainsAny(m.HostDir, ":,") {
			return fmt.Errorf("skill %s: its folder %q is not an absolute path a mount can carry", m.Name, m.HostDir)
		}
		seen[m.Name] = true
	}
	return nil
}

func (s RunSpec) validateNetwork() error {
	switch {
	case s.Network == "":
		return fmt.Errorf("a network is required (use \"none\" for no network)")
	case s.Network != "none" && s.Proxy == "" && s.Mode != "brainstorm":
		return fmt.Errorf("a run on a network needs the proxy address")
	case s.Mode == "brainstorm" && s.Network != "none":
		return fmt.Errorf("brainstorm runs on no network")
	}
	for _, n := range s.SecretEnv {
		if !envNameR.MatchString(n) {
			return fmt.Errorf("secret variable name %q is not a name", n)
		}
	}
	for _, kv := range s.Env {
		if i := strings.IndexByte(kv, '='); i < 1 || !envNameR.MatchString(kv[:i]) {
			return fmt.Errorf("env %q is not NAME=value", kv)
		}
	}
	return nil
}

// isolationFlags are the walls of the container itself: who it runs as, a read-only root, no capabilities, no new privileges, the seccomp profile of a browser env.
func (s RunSpec) isolationFlags() []string {
	a := []string{"--userns", "keep-id:uid=2001,gid=2001", "--user", "2001:2001", "--read-only-tmpfs=false", "--security-opt", "no-new-privileges"}
	if !naive.On("readonlyfs") { // M2.1 rails: the root file system is writable / capabilities are kept
		a = append(a, "--read-only")
	}
	if !naive.On("capdrop") {
		a = append(a, "--cap-drop", "ALL")
	}
	if s.SeccompProfile != "" {
		a = append(a, "--security-opt", "seccomp="+s.SeccompProfile)
	}
	return a
}

// limitFlags are the env version's resource limits, enforced by the host's cgroup.
func (s RunSpec) limitFlags() []string {
	a := []string{"--pids-limit", strconv.Itoa(s.Limits.Pids), "--cpus", s.Limits.CPUs}
	if !naive.On("memlimit") { // M2.1 rail: no memory limit
		a = append(a, "--memory", s.Limits.Memory, "--memory-swap", s.Limits.Memory)
	}
	if s.Limits.Shm != "" {
		a = append(a, "--shm-size", s.Limits.Shm)
	}
	return a
}

// workMode is the run's mode as far as /work goes, the one value both FACTORY_MODE (which the harness's ready check holds the mount to) and the mount flag are made from.
func (s RunSpec) workMode() string {
	if s.LookDir != "" && s.Mode == "rw" {
		return "ro"
	}
	return s.Mode
}

// envFlags: the proxy variables, the run's coordinates, fixed values, and the NAMES of secret variables (their values travel in the podman client's environment).
func (s RunSpec) envFlags() []string {
	var a []string
	if s.Proxy != "" {
		for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
			a = append(a, "-e", k+"="+s.Proxy)
		}
		a = append(a, "-e", "NO_PROXY=127.0.0.1,localhost") // loopback: only sockfwd, inside this container
	}
	a = append(a, "-e", "FACTORY_PROJECT="+s.Project, "-e", "FACTORY_CARD="+s.Card, "-e", "FACTORY_AGENT="+s.Agent, "-e", "FACTORY_MODE="+s.workMode())
	for _, kv := range s.Env {
		a = append(a, "-e", kv)
	}
	for _, n := range s.SecretEnv {
		a = append(a, "-e", n) // the value is in the client's environment, not here
	}
	return a
}

// mountFlags: /work is the only mount that differs between ro and rw, and is read-only in either when it shows a project's code (LookDir); state and outbox are writable in both (design 6.4), everything else is read-only.
func (s RunSpec) mountFlags() []string {
	d := strings.TrimRight(s.Dir, "/")
	w := strings.TrimRight(s.WorkDir, "/")
	if w == "" {
		w = d
	}
	work, flag := filepath.Join(w, "work"), "rw"
	if s.LookDir != "" {
		work = s.LookDir
	}
	if s.workMode() != "rw" && !naive.On("romode") { // M2.1 rail: ro mounts /work writable
		flag = "ro"
	}
	state := filepath.Join(w, "state")
	if s.ScratchVolume != "" { // a named volume, not a host path: nothing of the host's disk is at /state
		state = s.ScratchVolume
	}
	a := []string{
		"-v", work + ":/work:" + flag,
		"-v", state + ":/state:rw",
		"-v", filepath.Join(d, "outbox") + ":/outbox:rw",
		"-v", filepath.Join(d, "inbox") + ":/inbox:ro",
		"-v", filepath.Join(d, "config") + ":/config:ro",
		"-v", s.Harness + ":/opt/harness:ro"}
	if s.SelfDir != "" {
		a = append(a, "-v", s.SelfDir+":/paranoia:ro")
	}
	for _, m := range s.Skills {
		a = append(a, "-v", m.HostDir+":/skills/"+m.Name+":ro")
	}
	if s.SkillsNewDir != "" {
		a = append(a, "-v", s.SkillsNewDir+":/skills-new:rw")
	}
	if s.SecretsDir != "" {
		a = append(a, "-v", s.SecretsDir+":/run/secrets:ro")
	}
	if s.SocketDir != "" {
		a = append(a, "-v", s.SocketDir+":/run/factory:rw")
	}
	return a
}

// IsolationFlags are the container walls of a run (isolationFlags), for a container the app starts outside a run: the smoke start of a freshly built project image
// (pkg/imagebuild) proves the image starts under exactly these.
func IsolationFlags(seccompProfile string) []string {
	return RunSpec{SeccompProfile: seccompProfile}.isolationFlags()
}

// LimitFlags are the resource limits of a run (limitFlags), for the same smoke start: it runs under the limits a run would.
func LimitFlags(l Limits) []string {
	return RunSpec{Limits: l}.limitFlags()
}
