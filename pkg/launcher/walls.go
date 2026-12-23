package launcher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/ready"
)

// NetConfig is where the runs' networks live and where the egress proxy is (design 6.3).
type NetConfig struct {
	Base      string // first two octets of the run subnets: "10.90" in prod, "10.91" in CI
	First     int    // first and last third octet a run may take
	Last      int
	Squid     string // name of the egress proxy's container, attached to every run network under Alias
	Alias     string // the name a run reaches the proxy by; default "egress"
	ProxyPort int    // default 3128
	ListsDir  string // <ListsDir>/<a.b.c>.list is the hosts of the run on that /24 (cmd/aclhelper)
}

// Broker is what the launcher needs of the broker (pkg/broker): open the run's grant and wait for its socket, and hand out the environment the run needs from the vault.
type Broker interface {
	// Open makes the run's grant (what the broker allows it) and the directory of its socket, and returns when the socket answers. Safe to repeat for one run.
	Open(ctx context.Context, sp contract.WakeSpec, socketDir string) error
	// RunEnv returns the secrets of the run's start: the provider key by variable name (handed to podman through its environment, never its argv), and the env's tool credentials by
	// file name (written to the run's directory under SecretsRoot, mounted read-only at /run/secrets).
	RunEnv(ctx context.Context, sp contract.WakeSpec) (contract.RunSecrets, error)
	// Result returns the typed result the run recorded through submit_result (nil when it recorded none): the verdict of a run is what its agent said to the broker, and nothing a file
	// in its outbox claims (design 6.6).
	Result(ctx context.Context, container string) (json.RawMessage, error)
}

// Walls is the M2.1 launcher: every run in its own container on its own --internal network, behind the egress proxy, with the flags of design 6.2. It keeps Step's
// inspect, stop, inventory and result reading (the engine's interface does not change) and replaces what is started and how.
type Walls struct {
	Step
	Net    NetConfig
	Limits func(contract.WakeSpec) Limits // nil: DefaultLimits
	// Open says (and records on the run row, before the list opens) whether the run's list also holds the open-egress entry (environment.OpenEgress): only this run path may write it, after CheckHosts, never a list a caller names (an image build's recipe, an env row).
	Open  func(context.Context, contract.WakeSpec) (bool, error)
	Hosts func(context.Context, contract.WakeSpec) ([]string, error) // the egress list of this run (env hosts whose allowed_in matches the mode); nil: none, everything is refused
	// Never returns the hosts that may be on no list, ever (the real site: a setting the owner edits). Prepare refuses a list that names one, and writes the same hosts to
	// <ListsDir>/never.list, which the proxy's helper checks before any run's own list. nil: none.
	Never func(context.Context) ([]string, error)
	// SocketRoot is where the run socket directories are made: <SocketRoot>/<container name>. In prod /srv/ao_app/run, whose ACL lets ao_broker create the socket in it
	// (design 2.3). Empty: inside the run's own directory.
	SocketRoot string
	// SecretsRoot is a tmpfs directory of this user (in prod under $XDG_RUNTIME_DIR) where a run's tool credentials are written, <SecretsRoot>/<container name>/<file>, for the life of
	// its container (design 7: "Broker writes a host tmpfs file, mounted at /run/secrets, wiped after the wake"). Empty: a run whose env gives tool credentials is refused in words.
	SecretsRoot string
	Broker      Broker // nil: no socket, no secret env
	// Recall asks memory for the card's text through the run's own broker socket and records the answer on the run (broker.Opener.Recall), so the starting brief (ready.md) holds it whether or
	// not the agent calls memory (D17). It runs after the socket is open and before the render. A failure of memory is recorded by it; an error it returns (the database's) is logged and the run starts without a recall. nil: not asked.
	Recall func(ctx context.Context, sp contract.WakeSpec, socketDir string) error
	// Skills places the run's skills (design v3 M4 §6.1): one read-only folder per skill of the run's recorded plan, each from its source's export at the commit the run is given,
	// mounted at /skills/<name>, and for an agent with skill_write the clone it may write in, mounted at /skills-new. It records the commits on the run. nil: no skills are mounted.
	// TakeBack reads a finished run's clone back into the repository (Remove logs a failure: the clone stays for a later Remove).
	Skills   func(ctx context.Context, sp contract.WakeSpec) (SkillMounts, error)
	TakeBack func(ctx context.Context, containerName string) error
	// Work brings an agent's /work (its own clone, one per agent per card) up to the card's branch before a wake (design 9.4); WorkBack reads what an rw run committed back into the project's
	// repository (Walls.TakeWorkBack: the engine asks it when the run's container has exited). Both nil: no project keeps its work in git. A *gitsync.ConflictError from Work is a configuration problem naming the files.
	Work     func(ctx context.Context, sp contract.WakeSpec, workDir string) error
	WorkBack func(ctx context.Context, containerName string) error
	Entry    string                       // harness entry inside the container; default /opt/harness/run
	Seccomp  string                       // the browser's seccomp profile (WriteBrowserSeccomp); applied to the runs of a browser environment only
	Browser  func(contract.WakeSpec) bool // whether the run's environment holds a browser (env_versions.browser). nil: none does
	// Network records that the run holds its network from now on (octet and name), and NetworkGone that the run's network is gone (removed now, or found gone at teardown): the
	// proxy's log names a run only by its client address, and octets are reused, so its reader (pkg/egress) needs (octet, time window) per run after the network is gone. A failed
	// record stops Prepare: a run whose traffic cannot be told apart from the next one's is not started. NetworkGone reports its own failure (it cannot stop a removal). nil: nothing
	// is recorded.
	Network     func(ctx context.Context, sp contract.WakeSpec, octet int, network string) error
	NetworkGone func(ctx context.Context, name string)
	// Record writes the product's own records of the prepared run (cmd/ao: its card's changed files), once the broker holds the run's grant, so that the broker can take the run's
	// secrets out of them as they are written. Like Prepare it is asked again on every launch tick and must change nothing the second time. A failure stops Prepare. nil: none.
	Record func(ctx context.Context, sp contract.WakeSpec) error
	// Gave records what the launcher gave the prepared run (runs.received, its launcher half), after its skills are placed. Asked again on every launch tick, it replaces
	// what it wrote. A failure stops Prepare: a run whose evidence cannot be kept is not started. nil: nothing is recorded.
	Gave func(ctx context.Context, sp contract.WakeSpec, g Given) error
}

// DefaultLimits are used when nothing says otherwise; an env version overrides them (env_versions.memory, cpus, pids).
var DefaultLimits = Limits{Memory: "512m", CPUs: "1", Pids: 128}

var netNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func (w *Walls) netName(name string) string {
	if naive.On("sharednet") { // M2.1 rail: every run on one network
		return "aonet-shared"
	}
	return "aonet-" + name
}

func (w *Walls) alias() string {
	if w.Net.Alias != "" {
		return w.Net.Alias
	}
	return "egress"
}

func (w *Walls) port() int {
	if w.Net.ProxyPort > 0 {
		return w.Net.ProxyPort
	}
	return 3128
}

// proxyURL is how a run (and an image build) reaches the egress proxy on its own network.
func (w *Walls) proxyURL() string { return fmt.Sprintf("http://%s:%d", w.alias(), w.port()) }

// NetworkOctet returns the third octet of the run's network, or 0 when the network does not exist.
func (w *Walls) NetworkOctet(ctx context.Context, name string) (int, error) {
	out, rc, err := w.podRC(ctx, "network", "inspect", w.netName(name), "--format", "{{range .Subnets}}{{.Subnet}}{{end}}")
	if err != nil {
		return 0, err
	}
	if rc != 0 {
		return 0, nil // podman says it does not exist
	}
	return w.octetOf(strings.TrimSpace(out))
}

func (w *Walls) octetOf(subnet string) (int, error) {
	p := strings.Split(strings.TrimSuffix(subnet, "/24"), ".")
	if len(p) != 4 || p[0]+"."+p[1] != w.Net.Base {
		return 0, fmt.Errorf("network subnet %q is not in %s.0.0/16", subnet, w.Net.Base)
	}
	return strconv.Atoi(p[2])
}

// ensureNetwork gives the run its network and attaches the proxy to it. Safe to repeat and to race: the network is named after the container and podman refuses a second
// network of that name or an overlapping subnet, so the create is the atomic claim (podman-network-create(1): --subnet; an overlap is an error).
func (w *Walls) ensureNetwork(ctx context.Context, sp contract.WakeSpec) (int, error) {
	if err := w.Net.check(); err != nil {
		return 0, err
	}
	if !netNameRe.MatchString(sp.Name) {
		return 0, fmt.Errorf("container name %q is not usable", sp.Name)
	}
	oct, err := w.NetworkOctet(ctx, sp.Name)
	if err == nil && oct == 0 {
		oct, err = w.createOnFreeSubnet(ctx, sp)
	}
	if err != nil {
		return 0, err
	}
	if out, err := w.Pod(ctx, "network", "connect", "--alias", w.alias(), w.netName(sp.Name), w.Net.Squid); err != nil && !strings.Contains(out, "already") {
		return 0, fmt.Errorf("attach the proxy %s to %s: %v: %s", w.Net.Squid, w.netName(sp.Name), err, out)
	}
	return oct, nil
}

func (n NetConfig) check() error {
	if n.Base == "" || n.First < 1 || n.Last < n.First || n.Last > 250 || n.Squid == "" || n.ListsDir == "" {
		return fmt.Errorf("the network is not configured (base, octet range, proxy, lists dir)")
	}
	return nil
}

// createOnFreeSubnet tries the octets of the range from a point derived from the run's name until podman accepts one. Only "subnet taken" moves on to the next.
func (w *Walls) createOnFreeSubnet(ctx context.Context, sp contract.WakeSpec) (int, error) {
	h := fnv.New32a()
	h.Write([]byte(sp.Name))
	span := w.Net.Last - w.Net.First + 1
	start := int(h.Sum32() % uint32(span))
	var last string
	for i := 0; i < span; i++ {
		o := w.Net.First + (start+i)%span
		out, err := w.Pod(ctx, w.createArgs(sp, o)...)
		if err == nil {
			return o, nil
		}
		if cur, e2 := w.NetworkOctet(ctx, sp.Name); e2 == nil && cur != 0 { // another launch of the same run won
			return cur, nil
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if !strings.Contains(out, "subnet") {
			return 0, fmt.Errorf("podman network create: %v: %s", err, out)
		}
		last = out
	}
	return 0, fmt.Errorf("no free run subnet in %s.%d-%d.0/24: %s", w.Net.Base, w.Net.First, w.Net.Last, last)
}

func (w *Walls) createArgs(sp contract.WakeSpec, octet int) []string {
	a := []string{"network", "create"}
	if !naive.On("internal") { // M2.1 rail: a normal network, which reaches host services (S3)
		a = append(a, "--internal")
	}
	return append(a, "--subnet", fmt.Sprintf("%s.%d.0/24", w.Net.Base, octet), "--label", "ao.instance="+sp.Instance, "--label", "ao.run="+sp.RunKey, w.netName(sp.Name))
}

func (w *Walls) listFile(oct int) string {
	return filepath.Join(w.Net.ListsDir, fmt.Sprintf("%s.%d.list", w.Net.Base, oct))
}

// CheckHosts is the ONE place that decides whether a list may be written (a run's, and an image build's, pkg/imagebuild): only names, and none that the never list's one rule
// (ready.NeverHit, which the env editor shares: a host, or a leading-dot domain covering it or under it) refuses.
func CheckHosts(hosts, never []string) error {
	for _, h := range hosts {
		if !ready.HostSyntax(h) {
			return fmt.Errorf("host %q is not a host name", h)
		}
		if n, hit := ready.NeverHit(h, never); hit && !naive.On("neverhost") {
			return fmt.Errorf("host %s is on no list, ever (the real site is read-only for every run; it is, covers or sits under %s): refused", h, n)
		}
	}
	return nil
}

// neverHosts reads the never list and writes it where the proxy's helper reads it.
func (w *Walls) neverHosts(ctx context.Context) ([]string, error) {
	var never []string
	if w.Never != nil {
		var err error
		if never, err = w.Never(ctx); err != nil {
			return nil, fmt.Errorf("never list: %w", err)
		}
	}
	return never, writeHosts(filepath.Join(w.Net.ListsDir, "never.list"), never)
}

// writeList writes the run's egress list. The hosts were checked by CheckHosts.
func (w *Walls) writeList(oct int, hosts []string) error { return writeHosts(w.listFile(oct), hosts) }

// writeHosts writes a hosts file for the proxy's helper, atomically: the helper reads it while we write it.
func writeHosts(f string, hosts []string) error {
	tmp := f + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(hosts, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, f)
}

// openWall gives a run (or an image build, OpenBuildNetwork) its wall: the never list written for the proxy's helper and the hosts checked against it before anything is created,
// its own --internal network with the proxy attached, the network's window recorded (Network), and its egress list. Safe to repeat. teardown is its other half.
func (w *Walls) openWall(ctx context.Context, sp contract.WakeSpec, hosts []string, what string) (int, error) {
	never, err := w.neverHosts(ctx)
	if err != nil {
		return 0, err
	}
	if err := CheckHosts(hosts, never); err != nil {
		return 0, err
	}
	oct, err := w.ensureNetwork(ctx, sp)
	if err != nil {
		return 0, err
	}
	if w.Network != nil {
		if err := w.Network(ctx, sp, oct, w.netName(sp.Name)); err != nil {
			return 0, fmt.Errorf("record the %s's network: %w", what, err)
		}
	}
	return oct, w.writeList(oct, hosts)
}

// Prepare checks the image, makes the run's directories and its wall (openWall), and opens the run's grant at the broker. It is called again for every launch tick
// of the same run and changes nothing the second time. What it makes, Remove ends.
func (w *Walls) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	sp, err := w.Step.Prepare(ctx, sp)
	if err != nil {
		return sp, err
	}
	if w.Work != nil {
		if err := w.Work(ctx, sp, filepath.Join(w.Step.Workspace(sp), "work")); err != nil {
			return sp, workProblem(err)
		}
	}
	var hosts []string
	if w.Hosts != nil {
		if hosts, err = w.Hosts(ctx, sp); err != nil {
			return sp, fmt.Errorf("egress list: %w", err)
		}
	}
	oct, err := w.openWall(ctx, sp, hosts, "run")
	if err != nil {
		return sp, err
	}
	if w.Broker != nil {
		if err := makeSocketDir(w.socketDir(sp.Name)); err != nil {
			return sp, err
		}
		if err := w.Broker.Open(ctx, sp, w.socketDir(sp.Name)); err != nil {
			return sp, fmt.Errorf("broker: %w", err)
		}
	}
	if w.Open != nil { // after the broker stored the grant: the decision reads that stored grant, and records itself on the run row before the list opens (cmd/ao openEgress)
		open, err := w.Open(ctx, sp)
		if err != nil {
			return sp, fmt.Errorf("open egress: %w", err)
		}
		if open {
			if err := w.writeList(oct, append(append([]string{}, hosts...), environment.OpenEgress)); err != nil {
				return sp, err
			}
		}
	}
	if w.Record != nil {
		if err := w.Record(ctx, sp); err != nil {
			return sp, fmt.Errorf("record the run: %w", err)
		}
	}
	if w.Broker != nil && w.Recall != nil {
		if err := w.Recall(ctx, sp, w.socketDir(sp.Name)); err != nil { // memory never blocks a run: the brief then says nothing was recalled, and the agent calls recall itself
			log.Printf("launcher: memory at the start of %s: %v", sp.RunKey, err)
		}
	}
	if err := w.placeSkills(ctx, sp, hosts); err != nil { // before the render: the run row records the commit of each skill's source, and ready.md names what is mounted
		return sp, err
	}
	return sp, w.writeRendered(ctx, sp)
}

// ProxyUp says whether the egress proxy's container is running (readiness: "squid up").
func (w *Walls) ProxyUp(ctx context.Context) error {
	out, err := w.Pod(ctx, "inspect", w.Net.Squid, "--format", "{{.State.Running}}")
	if err != nil || out != "true" {
		return fmt.Errorf("the container %s is not running (%s)", w.Net.Squid, cut.Keep(strings.Join(strings.Fields(out), " ")))
	}
	return nil
}

// ImagePresent says whether the image is in this box's store (readiness: a pull inside a transition could hang the card, so images are pulled beforehand). Only "does not exist" is false;
// a podman that cannot answer is an error.
func (w *Walls) ImagePresent(ctx context.Context, ref string) (bool, error) {
	_, rc, err := w.podRC(ctx, "image", "exists", ref)
	switch {
	case err != nil:
		return false, err
	case rc == 0:
		return true, nil
	case rc == 1:
		return false, nil
	}
	return false, fmt.Errorf("podman image exists: exit %d", rc)
}

func (w *Walls) socketDir(name string) string {
	if w.SocketRoot != "" {
		return filepath.Join(w.SocketRoot, name)
	}
	return filepath.Join(w.Dir(name), "sock")
}

// RunSpec maps a wake to the argv input. It is separate so a test can look at the mapping.
func (w *Walls) RunSpec(sp contract.WakeSpec) RunSpec {
	lim := DefaultLimits
	if w.Limits != nil {
		lim = w.Limits(sp)
	}
	rs := RunSpec{Name: sp.Name, RunKey: sp.RunKey, Instance: sp.Instance, Image: sp.Image, Harness: sp.Harness, Verb: sp.Verb, Arg: "/inbox/msg.json", Mode: sp.Mode,
		Project: sp.Project, Card: sp.CardKey, Agent: sp.Agent, Dir: w.Dir(sp.Name), WorkDir: w.Workspace(sp), Network: w.netName(sp.Name), Proxy: w.proxyURL(),
		Limits: lim, Entry: w.Entry}
	if w.Browser != nil && w.Browser(sp) {
		rs.SeccompProfile = w.Seccomp
	}
	rs.ScratchVolume = sp.ScratchVolume
	if w.Broker != nil {
		rs.SocketDir = w.socketDir(sp.Name)
		rs.Env = append(rs.Env, "FACTORY_BROKER=1") // the harness then treats a missing socket as a broker that is down, not as "no broker needed"
	}
	return rs
}

func (w *Walls) runCmd2(ctx context.Context, sp contract.WakeSpec, sub ...string) (err error) {
	rs := w.RunSpec(sp)
	defer func() { // a start that failed after the credentials were written leaves none behind (no container will be Removed to wipe them)
		if err != nil && rs.SecretsDir != "" {
			if werr := w.wipeSecretFiles(sp.Name); werr != nil {
				err = errors.Join(err, fmt.Errorf("and its tool credentials could not be removed: %w", werr))
			}
		}
	}()
	var env []string
	if w.Broker != nil {
		sec, err := w.Broker.RunEnv(ctx, sp)
		if err != nil {
			return fmt.Errorf("run environment: %w", err)
		}
		if rs.SecretsDir, err = w.writeSecretFiles(sp.Name, sec.Files); err != nil {
			return err
		}
		names := slices.Sorted(maps.Keys(sec.Env))
		for _, k := range names {
			rs.SecretEnv = append(rs.SecretEnv, k)
			env = append(env, k+"="+sec.Env[k])
		}
		if len(names) > 0 { // the harness takes every value it was given out of what it stores: it needs the names (not secret) of the variables that hold them
			rs.Env = append(rs.Env, "FACTORY_SECRET_ENV="+strings.Join(names, ","))
		}
	}
	if w.Skills != nil {
		m, err := w.Skills(ctx, sp)
		if err != nil {
			return fmt.Errorf("skills: %w", err)
		}
		rs.Skills, rs.SkillsNewDir = m.Skills, m.Write
	}
	args, err := PodmanArgs(sub, rs)
	if err != nil {
		return err
	}
	if out, err := w.podEnv(ctx, env, args...); err != nil {
		return fmt.Errorf("podman %s: %v: %s", sub[0], err, out)
	}
	return nil
}

// Start runs the container detached on the run's network. The runtime's own --timeout kills it at the absolute deadline even when the engine is down (S5b 9b).
func (w *Walls) Start(ctx context.Context, sp contract.WakeSpec) error {
	return w.runCmd2(ctx, sp, "run", "-d")
}

// CreateOnly makes the container as Start would and does not start it (test code: the soak's decoy).
func (w *Walls) CreateOnly(ctx context.Context, sp contract.WakeSpec) error {
	return w.runCmd2(ctx, sp, "create")
}

// Inspect is Step's, with one difference that matters: the typed result of an exited run (its verdict) is what the agent recorded through the broker's submit_result, read from the
// run's row. A result.json in the outbox is the harness's own report; it carries no verdict, and one that claims a verdict is not believed. A launcher with no broker has no tool to
// ask, so it keeps Step's reading of the file.
func (w *Walls) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	st, err := w.Step.Inspect(ctx, name)
	if err != nil || st.Status != "exited" {
		return st, err
	}
	if w.Broker == nil { // tests of the walls with no broker: the harness's report is the result. The product always has a broker (cmd/ao/walls.go).
		st.Result = st.Report
		return st, nil
	}
	if st.Result, err = w.Broker.Result(ctx, name); err != nil {
		return contract.ContainerState{}, fmt.Errorf("the run's typed result cannot be read: %w", err)
	}
	return st, nil
}

// Remove ends what Prepare and Start made, the newest first: the skills clone is read back, then the container, the wall (teardown), the socket directory and the tool credentials
// go. Each is ended whatever the others did, and the first failure is returned. A network is never removed with -f: while any container still uses it podman refuses, which is the
// right answer (a container that would not go away keeps its wall).
func (w *Walls) Remove(ctx context.Context, name string) error {
	if w.TakeBack != nil { // a clone the agent wrote is read back before anything is removed; a failure leaves it where it is, for the janitor's later Remove, and says why in the log
		if err := w.TakeBack(ctx, name); err != nil {
			log.Printf("launcher: the skills %s changed are not read back yet (they stay in its clone): %v", name, err)
		}
	}
	err := w.Step.Remove(ctx, name)
	terr := w.teardown(ctx, name)
	if w.Broker != nil {
		os.RemoveAll(w.socketDir(name)) // the grant ends with the run; the broker closes the socket itself, this removes the directory
	}
	werr := w.wipeSecretFiles(name)
	if werr != nil {
		werr = fmt.Errorf("remove the run's tool credentials: %w", werr)
	}
	return cmp.Or(err, terr, werr)
}

// TakeWorkBack reads what an rw run committed on the card's branch back into the project's repository (design 9.4). It is part of the run's ending, asked by the engine before the card
// moves on, and is no part of Remove: a removal cannot tell anyone that it failed.
func (w *Walls) TakeWorkBack(ctx context.Context, name string) error {
	if w.WorkBack == nil {
		return nil
	}
	return w.WorkBack(ctx, name)
}

// teardown is openWall's other half: the proxy detached, the network removed, then its list. The end of the network's window is recorded (NetworkGone) whether it is removed now or
// was gone already (or never made). A network still in use is left alone, and its list with it.
func (w *Walls) teardown(ctx context.Context, name string) error {
	oct, err := w.NetworkOctet(ctx, name)
	if err != nil {
		return err
	}
	if oct != 0 {
		if out, err := w.Pod(ctx, "network", "disconnect", w.netName(name), w.Net.Squid); err != nil && !strings.Contains(out, "not connected") && !strings.Contains(out, "no such") {
			return fmt.Errorf("detach the proxy from %s: %v: %s", w.netName(name), err, out)
		}
		if out, err := w.Pod(ctx, "network", "rm", w.netName(name)); err != nil {
			return fmt.Errorf("remove network %s: %v: %s", w.netName(name), err, out)
		}
		os.Remove(w.listFile(oct))
	}
	if w.NetworkGone != nil {
		w.NetworkGone(ctx, name)
	}
	return nil
}

// SweepNetworks removes run networks (and their lists) of this instance that have no container and are older than minAge, and lists that belong to no network any more. A network
// is made in Prepare, before its container exists, so a young one is never touched. With dry set it only lists. It is what `ao janitor` calls. The names come back: networks as
// their name, lists as "list <file>".
func (w *Walls) SweepNetworks(ctx context.Context, minAge time.Duration, dry bool) ([]string, error) {
	out, err := w.Pod(ctx, "network", "ls", "--filter", "label=ao.instance="+w.Instance, "--format", "{{.Name}}")
	if err != nil {
		return nil, fmt.Errorf("podman network ls: %v: %s", err, out)
	}
	var gone []string
	var errs []error // a network that cannot be removed is reported, and the sweep goes on with the rest
	for _, n := range strings.Fields(out) {
		name, ok := strings.CutPrefix(n, "aonet-")
		if !ok {
			continue
		}
		old, err := w.networkOlderThan(ctx, n, minAge)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !old {
			continue
		}
		if _, rc, err := w.podRC(ctx, "container", "exists", name); err != nil || rc != 1 { // only "does not exist" frees the network
			continue
		}
		if !dry {
			if err := w.teardown(ctx, name); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		gone = append(gone, n)
	}
	lists, err := w.sweepLists(ctx, minAge, dry)
	return append(gone, lists...), errors.Join(append(errs, err)...)
}

func (w *Walls) networkOlderThan(ctx context.Context, net string, minAge time.Duration) (bool, error) {
	cr, _, err := w.podRC(ctx, "network", "inspect", net, "--format", "{{.Created.Unix}}")
	if err != nil {
		return false, err
	}
	sec, perr := strconv.ParseInt(strings.TrimSpace(cr), 10, 64)
	return perr == nil && time.Since(time.Unix(sec, 0)) >= minAge, nil
}

// sweepLists removes egress lists whose subnet no run network has (the network was removed some other way): a list outlives its network only by accident, and a stale one would
// hand the next run on that subnet somebody else's hosts until Prepare rewrites it.
func (w *Walls) sweepLists(ctx context.Context, minAge time.Duration, dry bool) ([]string, error) {
	files, _ := filepath.Glob(filepath.Join(w.Net.ListsDir, w.Net.Base+".*.list"))
	var gone []string
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil || time.Since(fi.ModTime()) < minAge {
			continue
		}
		var oct int
		if _, err := fmt.Sscanf(filepath.Base(f), w.Net.Base+".%d.list", &oct); err != nil {
			continue
		}
		if has, err := w.hasNetworkOnOctet(ctx, oct); err != nil || has {
			continue
		}
		gone = append(gone, "list "+filepath.Base(f))
		if !dry {
			os.Remove(f)
		}
	}
	return gone, nil
}

func (w *Walls) hasNetworkOnOctet(ctx context.Context, oct int) (bool, error) {
	out, err := w.Pod(ctx, "network", "ls", "--format", "{{range .Subnets}}{{.Subnet}} {{end}}")
	if err != nil {
		return false, err
	}
	return strings.Contains(out, fmt.Sprintf("%s.%d.0/24", w.Net.Base, oct)), nil
}

// makeSocketDir makes the directory in which the broker (another user) binds the run's socket. In production /srv/ao_app/run carries a default ACL that gives ao_broker rwx; the
// ACL mask of a new directory is its GROUP bits, so a directory made with 0700 has mask --- and the broker's entry is hidden: "bind: permission denied", every run of the
// deployed instance "not ready" (found by M2.5 on the deployed instance, which the CI never sees: there both users are ao_ci). The group bits are rwx so that the mask lets the entry
// through; the group is ao_app's own, and other users have nothing.
func makeSocketDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o770)
}
