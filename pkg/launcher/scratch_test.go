package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// Slice 10 (the researcher's scratch): a run that is given a scratch volume has it, and nothing of the host, at /state. The host's own state directory is not mounted for it, and a volume
// name that is not a plain name is refused before anything is built.
func TestAScratchVolumeIsTheOnlyStateMount(t *testing.T) {
	s := base()
	s.Mode, s.Dir, s.WorkDir, s.ScratchVolume = "ro", "/runs/r1", "", "ao-scratch-t-chat7"
	a := args(t, s)
	if !has(a, "-v", "ao-scratch-t-chat7:/state:rw") {
		t.Errorf("the scratch volume is not at /state: %v", a)
	}
	for _, x := range a {
		if strings.HasSuffix(x, ":/state:rw") && x != "ao-scratch-t-chat7:/state:rw" {
			t.Errorf("a host directory is also mounted at /state: %s", x)
		}
	}
	s.ScratchVolume = "../etc"
	if _, err := PodmanArgs([]string{"run", "-d"}, s); err == nil {
		t.Error("a volume name with a path in it was accepted")
	}
}

// podmanStub is a podman that records its calls, knows the volumes of a file and says where a volume is.
func podmanStub(t *testing.T) (st *Step, calls func() string, mp string) {
	t.Helper()
	dir := t.TempDir()
	mp = filepath.Join(dir, "mp")
	os.MkdirAll(mp, 0o755)
	script := `#!/bin/sh
echo "$@" >> ` + dir + `/calls
case "$1 $2" in
 "image exists") exit 0;;
 "volume exists") grep -qx "$3" ` + dir + `/vols 2>/dev/null; exit $?;;
 "volume create") echo "$@" | awk '{print $NF}' >> ` + dir + `/vols; exit 0;;
 "volume inspect") echo ` + mp + `; exit 0;;
 "volume ls") cat ` + dir + `/vols 2>/dev/null; exit 0;;
 "volume rm") grep -vx "$4" ` + dir + `/vols > ` + dir + `/vols.new 2>/dev/null; mv ` + dir + `/vols.new ` + dir + `/vols; exit 0;;
esac
exit 0
`
	stub := filepath.Join(dir, "podman")
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Step{Podman: stub, RunDir: dir, Instance: "t"}, func() string { b, _ := os.ReadFile(dir + "/calls"); return string(b) }, mp
}

// Prepare of a run with a scratch volume makes the volume once (labelled, so the janitor can find it), makes no state directory on the host, and continues a session only when the VOLUME
// holds one: a first call starts, a later one in the same chat delivers.
func TestPrepareMakesTheScratchVolumeOnceAndResumesOnlyItsSession(t *testing.T) {
	st, calls, mp := podmanStub(t)
	ctx := context.Background()
	sp := contract.WakeSpec{Name: "r1", Image: "x@sha256:abc", Verb: "deliver", ScratchVolume: "ao-scratch-t-chat7"}
	got, err := st.Prepare(ctx, sp)
	if err != nil || got.Verb != "start" {
		t.Fatalf("a first call: verb %q, %v; want start", got.Verb, err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir("r1"), "state")); err == nil {
		t.Error("a state directory was made on the host for a run with a scratch volume")
	}
	os.WriteFile(filepath.Join(mp, "session"), []byte("0b9c5a4e-1111-4222-8333-444455556666\n"), 0o600)
	if got, err = st.Prepare(ctx, contract.WakeSpec{Name: "r2", Image: "x@sha256:abc", Verb: "deliver", ScratchVolume: "ao-scratch-t-chat7"}); err != nil || got.Verb != "deliver" {
		t.Fatalf("a later call: verb %q, %v; want deliver (the volume holds a session)", got.Verb, err)
	}
	c := calls()
	if n := strings.Count(c, "volume create"); n != 1 || !strings.Contains(c, "ao.scratch=1") || !strings.Contains(c, "ao.instance=t") {
		t.Errorf("the volume was created %d times, labelled? calls:\n%s", n, c)
	}
}

// The janitor's three verbs: the scratch volumes of this instance, the bytes in one, and its removal (forced: a stopped container of it does not keep it).
func TestScratchVolumesAreListedMeasuredAndRemoved(t *testing.T) {
	st, calls, mp := podmanStub(t)
	ctx := context.Background()
	if err := st.EnsureScratchVolume(ctx, "ao-scratch-t-chat1"); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureScratchVolume(ctx, "ao-scratch-t-chat2"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(mp, "a"), make([]byte, 3000), 0o600)
	os.MkdirAll(filepath.Join(mp, "d"), 0o755)
	os.WriteFile(filepath.Join(mp, "d", "b"), make([]byte, 2000), 0o600)
	os.Symlink("/etc/passwd", filepath.Join(mp, "link"))
	if n, err := st.ScratchBytes(ctx, "ao-scratch-t-chat1"); err != nil || n < 5000 || n > 6000 {
		t.Errorf("bytes %d (%v), want about 5000, a link counting as itself and not as its target", n, err)
	}
	names, err := st.ScratchVolumes(ctx)
	if err != nil || len(names) != 2 {
		t.Fatalf("listed %v (%v)", names, err)
	}
	if err := st.RemoveScratchVolume(ctx, "ao-scratch-t-chat1"); err != nil {
		t.Fatal(err)
	}
	if names, _ = st.ScratchVolumes(ctx); len(names) != 1 || names[0] != "ao-scratch-t-chat2" || !strings.Contains(calls(), "volume rm -f ao-scratch-t-chat1") {
		t.Errorf("after the removal: %v\n%s", names, calls())
	}
}
