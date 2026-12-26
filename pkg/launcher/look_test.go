package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shippedReady runs the ready verb of the shipped fake harness against what the run's own flags say: the /work mount and FACTORY_MODE, /work writable only when its flag is rw.
// It answers ready.json. The harness names absolute paths, so a copy of it names folders of the test instead.
func shippedReady(t *testing.T, a []string, mode string) string {
	t.Helper()
	work, outbox := t.TempDir(), t.TempDir()
	for _, x := range a {
		if v, ok := strings.CutPrefix(x, "FACTORY_MODE="); ok && mode == "" {
			mode = v
		}
		if strings.Contains(x, ":/work:") && strings.HasSuffix(x, ":ro") {
			os.Chmod(work, 0o555)
		}
	}
	src, err := os.ReadFile("../../harness/fake/run")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "run")
	none := filepath.Join(t.TempDir(), "none")
	os.WriteFile(script, []byte(strings.NewReplacer("/work", work, "/outbox", outbox, "/run/factory/broker.sock", none, "/config/fake.json", none).Replace(string(src))), 0o755)
	cmd := exec.Command("sh", script, "ready")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "FACTORY_MODE=" + mode}
	cmd.Run()
	b, err := os.ReadFile(filepath.Join(outbox, "ready.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// PAR-221: a run that reads code has /work read-only in a read-write run too, is told FACTORY_MODE=ro by the same value, and the shipped harness calls it ready.
func TestCodeIsReadOnlyAndTheHarnessIsReady(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes into a 0555 folder")
	}
	chat := base()
	chat.Mode, chat.LookDir, chat.SelfDir = "rw", "/r/x/code/demo", "/usr/local/lib/paranoia/abc"
	a := args(t, chat)
	for _, want := range [][]string{{"-v", "/r/x/code/demo:/work:ro"}, {"-v", "/usr/local/lib/paranoia/abc:/paranoia:ro"}, {"-e", "FACTORY_MODE=ro"}} {
		if !has(a, want...) {
			t.Errorf("missing %v in %v", want, a)
		}
	}
	card := base()
	card.Mode, card.SelfDir = "rw", "/usr/local/lib/paranoia/abc"
	b := args(t, card)
	if !has(b, "-v", "/r/x/work:/work:rw") || !has(b, "-e", "FACTORY_MODE=rw") {
		t.Errorf("a card's run keeps its writable clone: %v", b)
	}
	for name, x := range map[string][]string{"a chat with code": a, "a card's run": b} {
		if r := shippedReady(t, x, ""); !strings.Contains(r, `"ready":true`) {
			t.Errorf("%s is not ready: %s", name, r)
		}
	}
	for name, r := range map[string]string{"read-only /work told rw": shippedReady(t, a, "rw"), "writable /work told ro": shippedReady(t, b, "ro")} {
		if !strings.Contains(r, "workdir_mode") {
			t.Errorf("%s was let through: %s", name, r)
		}
	}
	for _, bad := range []string{"rel", "/a:b"} {
		s := base()
		s.SelfDir = bad
		if _, err := PodmanArgs([]string{"run"}, s); err == nil {
			t.Errorf("SelfDir %q was taken", bad)
		}
	}
}
