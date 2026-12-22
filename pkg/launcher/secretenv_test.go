package launcher

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
)

// A secret reaches the run through the environment of the podman client and never through an argv (design 7; `ps` shows every argv to every user). The stub podman records its argv
// and the variable it was given.
func TestTheProviderKeyTravelsInTheClientsEnvironmentAndNeverInAnArgv(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + dir + "/argv\nprintf '%s' \"$PROVIDER_API_KEY\" > " + dir + "/env\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	const key = "sk-test-VALUE-0123456789"
	w := &Walls{Step: Step{Podman: stub, RunDir: dir}, Broker: stubBroker{env: map[string]string{"PROVIDER_API_KEY": key}}, Net: NetConfig{Base: "10.99", First: 1, Last: 2, Squid: "s", ListsDir: dir}}
	sp := contract.WakeSpec{RunKey: "r1", Name: "r1", Image: "localhost/x@sha256:" + strings.Repeat("a", 64), Harness: "/h", Verb: "start", Mode: "rw", Project: "p", CardKey: "P-1", CardUID: "c", Agent: "a",
		Instance: "ci"}
	if err := w.Start(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(filepath.Join(dir, "argv"))
	env, _ := os.ReadFile(filepath.Join(dir, "env"))
	if strings.Contains(string(argv), key) {
		t.Fatalf("the key is on the argv:\n%s", argv)
	}
	// the harness removes every value it was given from what it stores (slice-3 review, finding 2): it is told the NAMES, which are not secret
	if !strings.Contains(string(argv), "FACTORY_SECRET_ENV=PROVIDER_API_KEY\n") {
		t.Fatalf("the run is not told which of its variables are secrets:\n%s", argv)
	}
	if !strings.Contains(string(argv), "PROVIDER_API_KEY") || string(env) != key {
		t.Fatalf("the run is not given the key: argv names it=%v, client env=%q", strings.Contains(string(argv), "PROVIDER_API_KEY"), env)
	}
}

// secretsRoot is a tmpfs directory for a test where there is one (Linux: /dev/shm), as the launcher requires; elsewhere a plain temporary directory (the check is Linux's).
func secretsRoot(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		return t.TempDir()
	}
	d, err := os.MkdirTemp("/dev/shm", "ao-secrets-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// fn-envsecrets: the env's tool credentials (broker runEnv Files) are written for the start to the run's own directory on a tmpfs, 0400 in a 0700 directory of this user (keep-id maps it to the
// agent), mounted read-only at /run/secrets; never on the argv, never in the environment; gone when the run is removed. A launcher with no tmpfs directory refuses such a run.
func TestAToolCredentialIsAReadOnlyFileOfTheRunAndNeverOnTheArgv(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+dir+"/argv\nenv > "+dir+"/env\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const pass = "tool-admin-PASS-0815-xyz"
	root := secretsRoot(t)
	w := &Walls{Step: Step{Podman: stub, RunDir: dir}, SecretsRoot: root, Broker: stubBroker{files: map[string]string{"admin-password": pass}}, Net: NetConfig{Base: "10.99", First: 1, Last: 2, Squid: "s", ListsDir: dir}}
	sp := contract.WakeSpec{RunKey: "r1", Name: "r1", Image: "localhost/x@sha256:" + strings.Repeat("a", 64), Harness: "/h", Verb: "start", Mode: "rw", Project: "p", CardKey: "P-1", CardUID: "c", Agent: "a",
		Instance: "ci"}
	os.MkdirAll(filepath.Join(root, "r1"), 0o700)
	os.WriteFile(filepath.Join(root, "r1", "stale"), []byte("from an earlier start"), 0o400)
	if err := w.Start(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(filepath.Join(dir, "argv"))
	env, _ := os.ReadFile(filepath.Join(dir, "env"))
	if strings.Contains(string(argv), pass) || strings.Contains(string(env), pass) {
		t.Fatal("the tool credential is on the argv or in the podman client's environment")
	}
	sec := filepath.Join(root, "r1")
	if !strings.Contains(string(argv), "-v\n"+sec+":/run/secrets:ro\n") {
		t.Fatalf("the run's credential directory is not mounted read-only at /run/secrets:\n%s", argv)
	}
	f := filepath.Join(sec, "admin-password")
	b, err := os.ReadFile(f)
	fi, _ := os.Stat(f)
	di, _ := os.Stat(sec)
	if err != nil || string(b) != pass || fi.Mode().Perm() != 0o400 || di.Mode().Perm() != 0o700 {
		t.Fatalf("the file: %v %q, mode %v, directory %v; want the value, 0400 in 0700", err, b, fi.Mode(), di.Mode())
	}
	if _, err := os.Stat(filepath.Join(sec, "stale")); err == nil {
		t.Error("a file of an earlier start is still there: the directory is not made again per start")
	}
	w.Remove(context.Background(), "r1")
	if _, err := os.Stat(sec); err == nil {
		t.Error("the tool credential outlives the run's removal")
	}
	w.SecretsRoot = ""
	if err := w.Start(context.Background(), sp); err == nil || !strings.Contains(err.Error(), "tmpfs") {
		t.Errorf("a launcher with no tmpfs directory started a run that has tool credentials: %v", err)
	}
	w.Broker = stubBroker{}
	if err := w.Start(context.Background(), sp); err != nil {
		t.Errorf("a run with no tool credential needs no directory (control): %v", err)
	}
	if argv, _ := os.ReadFile(filepath.Join(dir, "argv")); strings.Contains(string(argv), "/run/secrets") {
		t.Error("a run with no tool credential mounts /run/secrets")
	}
}

// On the box a credential is never written to a disk (it would outlive the wake): a SecretsRoot that is not a tmpfs refuses the start.
func TestAToolCredentialIsNeverWrittenOutsideATmpfs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the tmpfs check is Linux's (statfs)")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	os.WriteFile(stub, []byte("#!/bin/sh\n"), 0o755)
	if isTmpfs(dir) == nil {
		t.Skip("the test's temporary directory is itself a tmpfs here")
	}
	w := &Walls{Step: Step{Podman: stub, RunDir: dir}, SecretsRoot: filepath.Join(dir, "sec"), Broker: stubBroker{files: map[string]string{"f": "value-12345678"}}, Net: NetConfig{Base: "10.99", First: 1, Last: 2, Squid: "s", ListsDir: dir}}
	sp := contract.WakeSpec{RunKey: "r1", Name: "r1", Image: "localhost/x@sha256:" + strings.Repeat("a", 64), Harness: "/h", Verb: "start", Mode: "rw", Instance: "ci"}
	if err := w.Start(context.Background(), sp); err == nil || !strings.Contains(err.Error(), "not a tmpfs") {
		t.Fatalf("a credential was written to a disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sec", "r1", "f")); err == nil {
		t.Fatal("the file exists on the disk")
	}
}

// fn-envsecrets-fix 1, 7, 12: a dotfile name is refused (the harness's glob would not see it, so its value would not be masked); a start that fails after the files were written leaves
// none behind; a directory that cannot be wiped refuses the start; SweepSecrets removes what a lost Remove left (no container, old enough) and nothing of a live or a young run.
func TestToolCredentialFilesNeverOutliveAFailedStartAndAreSwept(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"container exists\" ]; then [ \"$3\" = live ] && exit 0; exit 1; fi\n[ -f " + dir + "/fail ] && { echo boom; exit 1; }\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	root := secretsRoot(t)
	w := &Walls{Step: Step{Podman: stub, RunDir: dir}, SecretsRoot: root, Broker: stubBroker{files: map[string]string{".netrc": "value-12345678"}}, Net: NetConfig{Base: "10.99", First: 1, Last: 2, Squid: "s", ListsDir: dir}}
	sp := contract.WakeSpec{RunKey: "r1", Name: "r1", Image: "localhost/x@sha256:" + strings.Repeat("a", 64), Harness: "/h", Verb: "start", Mode: "rw", Instance: "ci"}
	ctx := context.Background()
	if err := w.Start(ctx, sp); err == nil || !strings.Contains(err.Error(), ".netrc") {
		t.Fatalf("a dotfile name was written: %v", err)
	}
	w.Broker = stubBroker{files: map[string]string{"pw": "value-12345678"}}
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600)
	if err := w.Start(ctx, sp); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("the stub's podman should fail the start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "r1")); err == nil {
		t.Error("a start that failed left its tool credentials behind")
	}
	os.Remove(filepath.Join(dir, "fail"))
	if os.Getuid() != 0 { // root removes whatever the mode says
		os.MkdirAll(filepath.Join(root, "r1", "sub"), 0o700)
		os.WriteFile(filepath.Join(root, "r1", "sub", "old"), []byte("x"), 0o400)
		os.Chmod(filepath.Join(root, "r1", "sub"), 0o500)
		if err := w.Start(ctx, sp); err == nil || !strings.Contains(err.Error(), "cannot be removed") {
			t.Errorf("a start went on over credentials it could not remove: %v", err)
		}
		os.Chmod(filepath.Join(root, "r1", "sub"), 0o700)
	}
	for _, n := range []string{"orphan", "live", "young"} {
		os.MkdirAll(filepath.Join(root, n), 0o700)
		os.WriteFile(filepath.Join(root, n, "pw"), []byte("value-12345678"), 0o400)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(root, "orphan"), old, old)
	os.Chtimes(filepath.Join(root, "live"), old, old)
	if gone, err := w.SweepSecrets(ctx, 10*time.Minute, true); err != nil || strings.Join(gone, ",") != "secrets orphan" {
		t.Fatalf("dry sweep: %v %v", gone, err)
	}
	if _, err := os.Stat(filepath.Join(root, "orphan")); err != nil {
		t.Fatal("a dry sweep removed something")
	}
	if gone, err := w.SweepSecrets(ctx, 10*time.Minute, false); err != nil || len(gone) != 1 {
		t.Fatalf("sweep: %v %v", gone, err)
	}
	for n, want := range map[string]bool{"orphan": false, "live": true, "young": true} {
		if _, err := os.Stat(filepath.Join(root, n)); (err == nil) != want {
			t.Errorf("%s: there=%v, want %v", n, err == nil, want)
		}
	}
}
