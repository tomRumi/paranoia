package imagebuild

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agent_orchestrator/pkg/launcher"
)

// Plan is what a build's unit does, written by Runner.launch into <dir>/plan.json and run by RunJob (`ao imagebuild-job <dir>`). Every value is the app's; the recipe is a file.
type Plan struct {
	Podman    string
	Bases     []string // the declared bases (CheckBases): the only images pulled, the only images the builder sees
	Builder   string   // the builder image, by digest
	Container string   // the builder container's name, <unit>-builder (Reconcile removes it by that name)
	Net       launcher.BuildNet
	Ref       string // the tag the build makes, localhost/ao-project-<slug>:<id>
	Limits    Limits
}

func (p Plan) write(dir string) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "plan.json"), b, 0o600)
}

// LogMax is the most a build's log file holds (8 MiB); what a build writes past it is dropped, with one line saying so. The page shows the end of it.
const LogMax = 8 << 20

// Cmd runs one command with its output going to w. RunJob's commands; a test gives its own.
type Cmd func(ctx context.Context, w io.Writer, name string, args ...string) error

func execCmd(ctx context.Context, w io.Writer, name string, args ...string) error {
	c := exec.CommandContext(ctx, name, args...)
	c.Stdout, c.Stderr = w, w
	return c.Run()
}

// RunJob is a build, inside its unit:
//  1. pull each declared base into the build's own store (<dir>/store, not the app's), over the box's network: the only pulls of a build;
//  2. refuse a base whose config carries ONBUILD triggers;
//  3. run the builder: podman in a container (the pinned builder image), whose only network is the holder's (the build's wall) and whose only images are that store, mounted
//     read-only as an additional image store. It builds with --pull=never and --no-cache and saves the image to <dir>/work/out.tar. Its RUN steps are processes of the builder
//     (the builder image builds with chroot isolation), so its memory, cpu and process limits are theirs, and "RUN --network=host" is the builder's network, the wall;
//  4. load the image into the app's store, under Ref, once the archive is shown to hold that one image and no other tag (onlyRef).
//
// It stops at the owner's time limit and removes its builder then. The disk limit: it does not start unless the disk holding <dir> has the limit free, and every diskPoll
// it measures <dir> (the build's store, runroot, work and out.tar: everything a build writes) and stops when that passes the limit. So a build can overshoot by what it writes
// in one poll (seconds), and the measure counts what is in <dir>, not other users of the disk. Any error is a failed build; Reconcile says which in words and the log has the rest.
func RunJob(ctx context.Context, dir string, run Cmd) error {
	raw, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		return err
	}
	var p Plan
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	if run == nil {
		run = execCmd
	}
	log := cappedLog(filepath.Join(dir, "build.log"))
	defer log.Close()
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT) // the unit stopped (fail, or its own time limit): remove the builder on the way out
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.Limits.Minutes)*time.Minute)
	defer cancel()
	defer func() { // the builder goes with the job, however it ends
		rctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		run(rctx, io.Discard, p.Podman, "rm", "-f", "-v", "-t", "0", "--ignore", p.Container)
	}()
	if err := diskFree(dir, p.Limits.DiskGiB); err != nil {
		fmt.Fprintf(log, "\n%s %v\n", time.Now().UTC().Format(time.RFC3339), err)
		return err
	}
	ctx, over := context.WithCancelCause(ctx)
	defer over(nil)
	go watchDisk(ctx, dir, p, run, over)
	err = job(ctx, dir, p, run, log)
	if cause := context.Cause(ctx); errors.Is(cause, errDiskFull) {
		err = cause
	} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("the build ran past its time limit of %d minutes and was stopped", p.Limits.Minutes)
	}
	if err != nil {
		fmt.Fprintf(log, "\n%s %v\n", time.Now().UTC().Format(time.RFC3339), err)
	}
	return err
}

func job(ctx context.Context, dir string, p Plan, run Cmd, log io.Writer) error {
	store := []string{"--root", filepath.Join(dir, "store"), "--runroot", filepath.Join(dir, "runroot"), "--storage-driver", "overlay"}
	for _, b := range p.Bases {
		fmt.Fprintf(log, "pulling base %s\n", b)
		if err := run(ctx, log, p.Podman, append(store, "pull", "-q", b)...); err != nil {
			return fmt.Errorf("pull of base %s failed: %v", b, err)
		}
		if err := onBuildEmpty(func(args ...string) (string, error) {
			var out strings.Builder
			err := run(ctx, &out, p.Podman, append(store, args...)...)
			return out.String(), err
		}, b); err != nil {
			return err
		}
	}
	if err := run(ctx, log, p.Podman, builderArgs(p, dir)...); err != nil {
		return fmt.Errorf("the build failed: %v", err)
	}
	out := filepath.Join(dir, "work", "out.tar")
	defer os.Remove(out)
	if err := onlyRef(out, p.Ref); err != nil { // the builder wrote the archive: what the app's store takes is checked first, so nothing else enters it
		return err
	}
	if err := run(ctx, log, p.Podman, "load", "-q", "-i", out); err != nil {
		return fmt.Errorf("loading the built image failed: %v", err)
	}
	return nil
}

// builderArgs is the podman run of the builder. What it has: the holder's network (the wall), the build's store read-only as /var/lib/shared (the builder image's additional
// image store), the work directory (recipe, an empty context, the output), the owner's limits, and "root" inside a rootless container (the app's own user outside; no
// --privileged, no capability added; /dev/fuse and label=disable are what a rootless podman in a rootless container needs, as spiked on the box 2026-11-12). What it has not:
// the app's image store, the host's network, any secret.
// builderCapDrop are the capabilities the builder never has, whatever the host's containers.conf adds: none of them is in rootless podman's default set, which the spike
// built with (2026-11-12), so dropping them changes nothing a build needs. The default set's own members (NET_BIND_SERVICE, SETPCAP, KILL...) stay until a box spike shows a
// build of the nested podman (chroot isolation, which hands its RUN steps the default set) without them.
const builderCapDrop = "NET_RAW,MKNOD,AUDIT_WRITE,SYS_ADMIN,NET_ADMIN,SYS_PTRACE,SYS_MODULE,SYS_RAWIO,SYS_TIME,SYS_BOOT,DAC_READ_SEARCH,LINUX_IMMUTABLE,IPC_LOCK,SYSLOG,BPF,PERFMON"

func builderArgs(p Plan, dir string) []string {
	a := []string{"run", "--rm", "--name", p.Container, "--network", "container:" + p.Net.Holder, "--security-opt", "label=disable", "--device", "/dev/fuse", "--user", "root",
		"--cap-drop", builderCapDrop,
		"--memory", p.Limits.Memory, "--memory-swap", p.Limits.Memory, "--cpus", strconv.FormatFloat(p.Limits.CPUs, 'f', -1, 64), "--pids-limit", strconv.Itoa(p.Limits.Pids),
		"-v", filepath.Join(dir, "store") + ":/var/lib/shared:ro", "-v", filepath.Join(dir, "work") + ":/work", p.Builder,
		"sh", "-c", `set -e; ref=$1; shift; podman build "$@" -t "$ref" /work/context; podman save -q -o /work/out.tar "$ref"`, "sh", p.Ref,
		"--pull=never", "--no-cache", "--network", "host", "--dns", p.Net.DNS, "--http-proxy=false"}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		a = append(a, "--build-arg", k+"="+p.Net.Proxy)
	}
	return append(a, "-f", "/work/Containerfile")
}

// onBuildEmpty refuses an image that carries ONBUILD triggers: a base with them would run them in the build, and a built image with them would run them in any later build
// FROM it. inspect is podman with the store to look in. Podman's inspect has no Config.OnBuild (box, podman 5.7: "can't evaluate field OnBuild"); the trigger shows in the image's
// history, as the "#(nop) ONBUILD ..." line of the layer that set it.
func onBuildEmpty(inspect func(args ...string) (string, error), image string) error {
	out, err := inspect("image", "inspect", "--format", `{{range .History}}{{.CreatedBy}}{{"\n"}}{{end}}`, image)
	if err != nil {
		return fmt.Errorf("cannot inspect %s: %v: %s", image, err, short(out))
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "#(nop) ONBUILD ") {
			return fmt.Errorf("image %s carries ONBUILD triggers (%s), which are not supported", image, short(strings.TrimSpace(l)))
		}
	}
	return nil
}

// cappedLog appends to a build's log and stops at LogMax.
func cappedLog(path string) io.WriteCloser {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nopCloser{io.Discard}
	}
	var n int64
	if st, err := f.Stat(); err == nil {
		n = st.Size()
	}
	return &capped{f: f, n: n, full: n >= LogMax}
}

type capped struct {
	f    *os.File
	n    int64
	full bool
}

func (c *capped) Write(b []byte) (int, error) {
	if c.full {
		return len(b), nil
	}
	if room := LogMax - c.n; int64(len(b)) > room {
		c.f.Write(b[:max(room, 0)])
		c.f.WriteString("\n[the log is at its limit of 8 MiB; the rest of the build's output is not kept]\n")
		c.full = true
		return len(b), nil
	}
	n, err := c.f.Write(b)
	c.n += int64(n)
	return len(b), err
}

func (c *capped) Close() error { return c.f.Close() }

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// onlyRef refuses a saved archive that would load anything but the build's own image into the app's store. The archive is the builder's output, so it is read as untrusted:
// podman save writes a docker-archive whose manifest.json lists each image with its tags; it must list exactly one image, tagged exactly ref, and carry no OCI index
// (index.json), and a legacy tag file (repositories, which podman save always writes) that names exactly ref and nothing else.
func onlyRef(path, ref string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("the build left no image archive: %v", err)
	}
	defer f.Close()
	var manifest []struct{ RepoTags []string }
	seen := false
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("the built image archive is not a tar: %v", err)
		}
		switch strings.TrimPrefix(h.Name, "./") {
		case "manifest.json":
			if seen {
				return fmt.Errorf("the built image archive has two manifests")
			}
			seen = true
			if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&manifest); err != nil {
				return fmt.Errorf("the built image archive's manifest cannot be read: %v", err)
			}
		case "index.json":
			return fmt.Errorf("the built image archive carries %s besides its manifest; only %s is loaded", h.Name, ref)
		case "repositories":
			var repos map[string]map[string]string
			if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&repos); err != nil {
				return fmt.Errorf("the built image archive's tag file cannot be read: %v", err)
			}
			var tags []string
			for repo, t := range repos {
				for tag := range t {
					tags = append(tags, repo+":"+tag)
				}
			}
			if len(tags) != 1 || tags[0] != ref {
				return fmt.Errorf("the built image archive's tag file names %v; only %s is loaded", tags, ref)
			}
		}
	}
	if !seen {
		return fmt.Errorf("the built image archive has no manifest")
	}
	if len(manifest) != 1 || len(manifest[0].RepoTags) != 1 || manifest[0].RepoTags[0] != ref {
		var tags []string
		for _, m := range manifest {
			tags = append(tags, "["+strings.Join(m.RepoTags, " ")+"]")
		}
		return fmt.Errorf("the built image archive holds %d image(s) tagged %s; only %s is loaded", len(manifest), strings.Join(tags, ", "), ref)
	}
	return nil
}

// errDiskFull is the cause a build is stopped with when its directory passes the disk limit.
var errDiskFull = errors.New("the build's files passed its disk limit")

// diskPoll is how often a running build's directory is measured.
var diskPoll = 10 * time.Second

// freeBytes is the space the disk holding path has free for the app's user.
var freeBytes = func(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// diskFree refuses to start a build the disk cannot hold.
func diskFree(dir string, gib int) error {
	free, err := freeBytes(dir)
	if err != nil {
		return fmt.Errorf("cannot read the free disk space for the build: %v", err)
	}
	if free < uint64(gib)<<30 {
		return fmt.Errorf("The image could not be built: it needs about %d GB of free disk and the server has %.1f GB. Free some disk, or lower the build disk limit on the Limits page", gib, float64(free)/(1<<30))
	}
	return nil
}

// watchDisk measures the build's directory every diskPoll, inside podman's user namespace (the store's files belong to the build's mapped users), and stops the build with
// errDiskFull when it is past the limit. A measure that fails is skipped: the next one counts.
func watchDisk(ctx context.Context, dir string, p Plan, run Cmd, over context.CancelCauseFunc) {
	t := time.NewTicker(diskPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var out strings.Builder
		if err := run(ctx, &out, p.Podman, "unshare", "du", "-sb", dir); err != nil {
			continue
		}
		f := strings.Fields(out.String())
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err == nil && n > int64(p.Limits.DiskGiB)<<30 {
			over(fmt.Errorf("%w (%d GiB): it had written %.1f GiB and was stopped", errDiskFull, p.Limits.DiskGiB, float64(n)/(1<<30)))
			return
		}
	}
}
