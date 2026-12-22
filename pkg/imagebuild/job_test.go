package imagebuild

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/launcher"
)

// fakeCmds records each command; behave answers one (output, error).
type fakeCmds struct {
	mu     sync.Mutex
	calls  []string
	behave func(ctx context.Context, a string) (string, error)
}

func (f *fakeCmds) run(ctx context.Context, w io.Writer, name string, args ...string) error {
	a := name + " " + strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, a)
	f.mu.Unlock()
	out, err := "", error(nil)
	if f.behave != nil {
		out, err = f.behave(ctx, a)
	} else if strings.Contains(a, "History") {
		out = "null"
	} else if strings.Contains(a, "--pull=never") { // the builder saves the image it built, as podman save does
		builderSaves(args, nil)
	}
	io.WriteString(w, out)
	return err
}

// builderSaves writes what a builder run (args) leaves in its work directory: a docker-archive whose manifest.json lists tags, by default the one image tagged the plan's Ref.
// extra files (name -> content) are added to the tar.
func builderSaves(args []string, tags [][]string, extra ...string) {
	var work, ref string
	for i, a := range args {
		if strings.HasSuffix(a, ":/work") {
			work = strings.TrimSuffix(a, ":/work")
		}
		if a == "sh" && i+1 < len(args) && strings.HasPrefix(args[i+1], "localhost/") {
			ref = args[i+1]
		}
	}
	if tags == nil {
		tags = [][]string{{ref}}
	}
	var m []map[string]any
	for _, t := range tags {
		m = append(m, map[string]any{"Config": "c.json", "RepoTags": t, "Layers": []string{"l.tar"}})
	}
	raw, _ := json.Marshal(m)
	f, _ := os.Create(filepath.Join(work, "out.tar"))
	defer f.Close()
	tw := tar.NewWriter(f)
	files := append([]string{"manifest.json", string(raw)}, extra...)
	for i := 0; i+1 < len(files); i += 2 {
		tw.WriteHeader(&tar.Header{Name: files[i], Mode: 0o644, Size: int64(len(files[i+1]))})
		tw.Write([]byte(files[i+1]))
	}
	tw.Close()
}

// What the builder saved is loaded into the app's store only when it is the build's own image and nothing else: another tag, a second image, an OCI index or a legacy
// tag file beside the manifest are refused, and podman load never runs.
func TestOnlyTheBuildsOwnImageIsLoaded(t *testing.T) {
	ref := plan().Ref
	for name, c := range map[string]struct {
		tags  [][]string
		extra []string
	}{
		"another tag":       {tags: [][]string{{"docker.io/library/debian:latest"}}},
		"a second tag":      {tags: [][]string{{ref, "localhost/ao-project-other:1"}}},
		"a second image":    {tags: [][]string{{ref}, {"localhost/evil:1"}}},
		"an OCI index":      {extra: []string{"index.json", `{"manifests":[]}`}},
		"a legacy tag file": {extra: []string{"repositories", `{"evil":{"1":"abc"}}`}},
	} {
		f := &fakeCmds{behave: func(_ context.Context, a string) (string, error) {
			if strings.Contains(a, "History") {
				return "null", nil
			}
			return "", nil
		}}
		inner := f.behave
		f.behave = func(ctx context.Context, a string) (string, error) {
			if strings.Contains(a, "--pull=never") {
				builderSaves(strings.Split(a, " "), c.tags, c.extra...)
			}
			return inner(ctx, a)
		}
		err := RunJob(context.Background(), jobDir(t, plan()), f.run)
		if err == nil || !strings.Contains(err.Error(), "only "+ref+" is loaded") || strings.Contains(f.all(), " load ") {
			t.Errorf("%s: err %v calls:\n%s", name, err, f.all())
		}
	}
}

func (f *fakeCmds) all() string { f.mu.Lock(); defer f.mu.Unlock(); return strings.Join(f.calls, "\n") }

func jobDir(t *testing.T, p Plan) string {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "work", "context"), 0o700)
	if err := p.write(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func plan() Plan {
	return Plan{Podman: "podman", Bases: []string{baseDeb, baseNode}, Builder: "quay.io/podman/stable@sha256:" + d64, Container: "u-builder", Ref: "localhost/ao-project-x:4",
		Net: launcher.BuildNet{Holder: "u", DNS: "10.90.7.1", Proxy: "http://egress:3128"}, Limits: Limits{Minutes: 1, Memory: "1g", CPUs: 1, Pids: 128, DiskGiB: 1}}
}

// The disk limit (Limits page, image_build_disk_gib): a build does not start when the disk has less than the limit free, and a running build whose directory passes the limit
// is stopped, its builder removed, in words.
func TestTheDiskLimitHoldsBeforeAndDuringABuild(t *testing.T) {
	free, poll := freeBytes, diskPoll
	t.Cleanup(func() { freeBytes, diskPoll = free, poll })
	freeBytes = func(string) (uint64, error) { return 512 << 20, nil } // half a GiB free, the limit is 1
	f := &fakeCmds{}
	err := RunJob(context.Background(), jobDir(t, plan()), f.run)
	if err == nil || !strings.Contains(err.Error(), "The image could not be built") || !strings.Contains(err.Error(), "needs about 1 GB of free disk and the server has 0.5 GB") || strings.Contains(f.all(), " pull ") {
		t.Fatalf("a build on a disk without room: err %v calls:\n%s", err, f.all())
	}
	freeBytes, diskPoll = func(string) (uint64, error) { return 100 << 30, nil }, 20*time.Millisecond
	f = &fakeCmds{behave: func(ctx context.Context, a string) (string, error) {
		switch {
		case strings.Contains(a, "History"):
			return "null", nil
		case strings.Contains(a, "unshare du -sb"):
			return fmt.Sprintf("%d\t/d\n", int64(3)<<29), nil // 1.5 GiB written
		case strings.Contains(a, "--pull=never"):
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "", nil
	}}
	done := make(chan error, 1)
	go func() { done <- RunJob(context.Background(), jobDir(t, plan()), f.run) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "disk limit (1 GiB)") || !strings.Contains(err.Error(), "1.5 GiB") || !strings.HasSuffix(f.all(), "rm -f -v -t 0 --ignore u-builder") || strings.Contains(f.all(), " load ") {
			t.Fatalf("a build past its disk limit: err %v calls:\n%s", err, f.all())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the build was not stopped at its disk limit")
	}
}

// The job pulls exactly the declared bases, into the build's own store (never the app's), then builds, then loads; and the builder is removed however it ends.
func TestTheJobPullsOnlyTheDeclaredBasesIntoItsOwnStore(t *testing.T) {
	f := &fakeCmds{}
	dir := jobDir(t, plan())
	if err := RunJob(context.Background(), dir, f.run); err != nil {
		t.Fatal(err)
	}
	var pulls []string
	for _, c := range f.calls {
		if strings.Contains(c, " pull ") {
			if !strings.Contains(c, "--root "+filepath.Join(dir, "store")) {
				t.Fatalf("a pull into the app's store: %s", c)
			}
			pulls = append(pulls, c[strings.LastIndex(c, " ")+1:])
		}
	}
	if strings.Join(pulls, " ") != baseDeb+" "+baseNode {
		t.Fatalf("pulls %v", pulls)
	}
	all := f.all()
	if !strings.Contains(all, "--pull=never") || !strings.Contains(all, "podman load -q -i "+filepath.Join(dir, "work", "out.tar")) || !strings.HasSuffix(all, "rm -f -v -t 0 --ignore u-builder") {
		t.Fatalf("calls:\n%s", all)
	}
}

// M3: a base whose config carries ONBUILD triggers is refused before the builder runs.
func TestABaseWithTriggersIsRefused(t *testing.T) {
	f := &fakeCmds{behave: func(_ context.Context, a string) (string, error) {
		if strings.Contains(a, "History") && strings.Contains(a, "node") {
			return "/bin/sh -c #(nop) ONBUILD RUN echo hi", nil
		}
		if strings.Contains(a, "History") {
			return "null", nil
		}
		return "", nil
	}}
	err := RunJob(context.Background(), jobDir(t, plan()), f.run)
	if err == nil || !strings.Contains(err.Error(), "ONBUILD") || strings.Contains(f.all(), "--pull=never") {
		t.Fatalf("err %v calls:\n%s", err, f.all())
	}
}

// A build that runs past its time limit is stopped, its builder removed, and the error says so.
func TestABuildPastItsLimitIsStopped(t *testing.T) {
	p := plan()
	p.Limits.Minutes = 0 // the deadline is now
	f := &fakeCmds{behave: func(ctx context.Context, a string) (string, error) {
		if strings.Contains(a, "--pull=never") {
			<-ctx.Done()
			return "", ctx.Err()
		}
		if strings.Contains(a, "History") {
			return "null", nil
		}
		return "", nil
	}}
	done := make(chan error, 1)
	go func() { done <- RunJob(context.Background(), jobDir(t, p), f.run) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "time limit") || !strings.HasSuffix(f.all(), "rm -f -v -t 0 --ignore u-builder") {
			t.Fatalf("err %v calls:\n%s", err, f.all())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not stop at its limit")
	}
}

// S4: the log never grows past LogMax, and says where it stopped.
func TestTheLogIsCapped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build.log")
	w := cappedLog(path)
	chunk := strings.Repeat("x", 1<<20)
	for i := 0; i < 10; i++ {
		fmt.Fprint(w, chunk)
	}
	w.Close()
	w = cappedLog(path) // a second writer (the app's note) sees the same cap
	fmt.Fprint(w, "more")
	w.Close()
	st, _ := os.Stat(path)
	b, _ := os.ReadFile(path)
	if st.Size() > LogMax+200 || !strings.Contains(string(b), "at its limit") {
		t.Fatalf("size %d", st.Size())
	}
}

// podman save always writes a legacy tag file; the one that names the build's own image is what a real build produces and is accepted (box, 2026-11-13: every real build was refused).
func TestTheTagFilePodmanSaveWritesIsAccepted(t *testing.T) {
	ref := plan().Ref
	dir := jobDir(t, plan())
	builderSaves([]string{"x", filepath.Join(dir, "work") + ":/work", "sh", ref}, nil, "repositories", `{"localhost/ao-project-x":{"4":"abc"}}`)
	if err := onlyRef(filepath.Join(dir, "work", "out.tar"), ref); err != nil {
		t.Fatal(err)
	}
}
