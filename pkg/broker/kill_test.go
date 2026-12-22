package broker

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Production test 1a' (design 15.2), for real: the broker PROCESS (the binary `ao-broker`) is killed with SIGKILL while a write is in flight at the back end. The model's call
// does not hang; the row stays `sent` while the broker is dead and is `unknown` when the next broker starts; the write that the back end took is not made a second time; and the
// run's socket answers again at the same path. (TestALostWriteIsUnknownAndNeverRepeated covers the back end that drops the connection; this one covers the broker that dies.)
func TestTheBrokerKilledMidWriteLeavesOneWriteAndAnUnknownRow(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ao-broker")
	build := exec.Command("go", "build", "-mod=vendor", "-o", bin, "agent_orchestrator/cmd/ao-broker")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the broker binary: %v\n%s", err, out)
	}
	w := newWorld(t, opts{mode: "rw"})
	w.up.block = make(chan struct{})
	g, err := BuildGrant(context.Background(), w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(g)
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET grant_json=$2, socket_dir=$3 WHERE run_key=$1`, w.key, raw, w.dir)
	d := t.TempDir()
	for k, v := range map[string]string{"broker-role-id": "rid-r", "broker-secret-id": "sid", "writer-role-id": "rid-w", "writer-secret-id": "sid"} {
		os.WriteFile(filepath.Join(d, k), []byte(v), 0o600)
	}
	start := func() *exec.Cmd {
		c := exec.Command(bin)
		c.Env = append(os.Environ(), "AO_DSN="+w.dsn, "AO_BAO_DIR="+d, "AO_BAO_ADDR="+w.bao.srv.URL, "AO_ADMIN_SOCK="+filepath.Join(d, "admin.sock"))
		c.Stdout, c.Stderr = io.Discard, io.Discard
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill() })
		return c
	}
	row := func() string {
		return w.q(`(SELECT string_agg(status,',') FROM ao.tool_calls WHERE run_id=$1 AND tool='update_page')`, w.runID)
	}
	c1 := start()
	w.waitSocket()
	done := make(chan int, 1)
	go func() {
		code, _ := w.raw("site", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"update_page","arguments":{"v":"written"}}}`)
		done <- code
	}()
	for i := 0; i < 100 && w.up.count("update_page") == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if row() != "sent" || w.up.count("update_page") != 1 {
		t.Fatalf("before the kill: row %q, back end took the write %d times (want sent, 1)", row(), w.up.count("update_page"))
	}
	c1.Process.Signal(syscall.SIGKILL)
	c1.Wait()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the model's call still hangs 10 s after the broker died")
	}
	if row() != "sent" {
		t.Errorf("with the broker dead the row is %q, want it left as `sent`", row())
	}
	close(w.up.block)
	time.Sleep(500 * time.Millisecond)
	start()
	var code int
	for i := 0; i < 50 && code != 200; i++ { // the new broker opens the same socket path
		time.Sleep(200 * time.Millisecond)
		code, _ = w.raw("site", `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"get_page","arguments":{}}}`)
	}
	if code != 200 {
		t.Fatalf("the socket does not answer again after the restart (last HTTP %d)", code)
	}
	if row() != "unknown" {
		t.Errorf("after the restart the row is %q, want unknown", row())
	}
	if n := w.up.count("update_page"); n != 1 {
		t.Errorf("the write reached the back end %d times, want exactly 1", n)
	}
}
