package ops

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/web/core"
)

// The watchdog script (ops/watchdog/ao-watchdog) on a fake /healthz (the real answer's struct, web/core Healthz with contract.Health, marshalled), a fake broker admin socket and a
// fake systemctl: dead (two misses, then one push), stale loop (one push at once, in pkg/ops StallText's words), ok ("back" once, only after 2 good checks in a row), a broker
// that is down too (not sent, said so, exit 1, sent on the next round once it is back), a crash loop (restarts growing), the heartbeat written on every run with its result as
// pkg/ops Watchdog reads it, and the address found from AO_LISTEN as the unit gives it (app.env). The push carries no topic: the broker resolves it.
func TestWatchdogScript(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("the watchdog needs %s on the box (ops/install.sh installs it): %v", tool, err)
		}
	}
	script, _ := filepath.Abs("../../ops/watchdog/ao-watchdog")
	var mode atomic.Value
	mode.Store("ok")
	healthz := func(loopAge float64) []byte {
		b, _ := json.Marshal(core.Healthz{OK: true, DB: true, Schema: 250, BinarySchema: 250, Revision: "abc1234", Engine: contract.Health{LoopAgeSeconds: loopAge}})
		return b
	}
	hz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case "stale":
			w.Write(healthz(95.2))
		case "503":
			w.WriteHeader(503)
			b, _ := json.Marshal(core.Healthz{OK: false, DB: false})
			w.Write(b)
		default:
			w.Write(healthz(0.3))
		}
	}))
	defer hz.Close()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	deadURL := "http://" + ln.Addr().String() + "/healthz"
	ln.Close()

	dir, err := os.MkdirTemp("", "wd") // short: a unix socket path has a length limit
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	os.MkdirAll(filepath.Join(dir, "run", "admin"), 0o755)
	sock := filepath.Join(dir, "run", "admin", "broker.sock")
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	restarts := filepath.Join(dir, "nrestarts")
	os.WriteFile(restarts, []byte("7\n"), 0o644)
	os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n[ \"$*\" = 'show ao.service -p NRestarts --value' ] && exec cat "+restarts+"\nexit 1\n"), 0o755)
	beat := filepath.Join(dir, "beat")
	var mu sync.Mutex
	var pushes []map[string]any
	var brokerDown atomic.Bool
	bl, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	bs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if brokerDown.Load() {
			http.Error(w, "the broker is shutting down", 503)
			return
		}
		var m map[string]any
		if r.URL.Path != "/notify" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil {
			http.Error(w, "bad", 400)
			return
		}
		mu.Lock()
		pushes = append(pushes, m)
		mu.Unlock()
		w.Write([]byte(`{"ok":true}`))
	})}
	go bs.Serve(bl)
	defer bs.Close()

	var beatWords string   // the last run's heartbeat as the app reads it
	clock := 1_700_000_000 // the script's clock (AO_WATCHDOG_NOW): the crash-loop window is passed by moving it, never by sleeping or by how long a run takes on a loaded box
	runEnv := func(where string) (string, int) {
		t.Helper()
		cmd := exec.Command("bash", script)
		os.Remove(beat)
		var env []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "AO_") {
				env = append(env, kv)
			}
		}
		cmd.Env = append(env, "PATH="+bin+":"+os.Getenv("PATH"), where, "AO_ADMIN_SOCK="+sock, "AO_WATCHDOG_STATE="+filepath.Join(dir, "state"),
			"AO_WATCHDOG_HEARTBEAT="+beat, "AO_WATCHDOG_NOW="+strconv.Itoa(clock))
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		r := Watchdog{Heartbeat: beat, Started: time.Now().Add(-time.Hour)}.Read()
		if r.Waiting || strings.Contains(r.Words, "cannot be read") || strings.Contains(r.Words, "never run") {
			t.Errorf("the run did not write a heartbeat the app can read: %+v", r)
		}
		beatWords = r.Words
		return strings.TrimSpace(string(out)), code
	}
	run := func(url string) (string, int) { t.Helper(); return runEnv("AO_HEALTHZ_URL=" + url) }
	n := func() int { mu.Lock(); defer mu.Unlock(); return len(pushes) }
	last := func() map[string]any { mu.Lock(); defer mu.Unlock(); return pushes[len(pushes)-1] }

	// the address from AO_LISTEN (app.env: its 127.0.0.1 entry), not AO_HEALTHZ_URL
	if out, _ := runEnv("AO_LISTEN=0.0.0.0:9," + strings.TrimPrefix(hz.URL, "http://")); out != "ao-watchdog: ok" || n() != 0 || !strings.HasSuffix(beatWords, ": ok") {
		t.Fatalf("ok via AO_LISTEN: %q, pushes %d, heartbeat %q", out, n(), beatWords)
	}
	// back: only after HOLD (2) good checks in a row
	back := func(what string) {
		t.Helper()
		before := n()
		if out, _ := run(hz.URL); n() != before || !strings.Contains(out, "clear for 1 of 2") {
			t.Fatalf("%s, first good check: %q, pushes %d (want no \"back\" yet)", what, out, n()-before)
		}
		if out, _ := run(hz.URL); n() != before+1 || last()["title"] != "Factory back" {
			t.Fatalf("%s, second good check: %q, pushes %d", what, out, n()-before)
		}
	}
	// dead: the first miss is not yet a problem, the second is pushed, the third is not pushed again
	if out, _ := run(deadURL); !strings.Contains(out, "missed (1 of 2") || n() != 0 {
		t.Fatalf("first miss: %q, pushes %d", out, n())
	}
	if out, _ := run(deadURL); !strings.Contains(out, "sent to the phone") || n() != 1 || !strings.HasSuffix(beatWords, ": sent: Factory down") {
		t.Fatalf("second miss: %q, pushes %d, heartbeat %q", out, n(), beatWords)
	}
	if p := last(); p["topic"] != nil || p["priority"] != 5.0 || !strings.Contains(p["text"].(string), "does not answer its health check") {
		t.Errorf("down push: %v", p)
	}
	if out, _ := run(deadURL); !strings.Contains(out, "already sent") || n() != 1 {
		t.Fatalf("third miss: %q, pushes %d", out, n())
	}
	if out, _ := run(hz.URL); n() != 1 || !strings.Contains(out, "clear for 1 of 2") {
		t.Fatalf("after a flap: %q, pushes %d", out, n())
	}
	run(deadURL) // a flap: one miss, not yet a problem, still breaks the good checks
	back("dead")
	// a 503 (database down) is a miss like no answer
	mode.Store("503")
	run(hz.URL)
	run(hz.URL)
	if n() != 3 {
		t.Fatalf("503 twice: pushes %d", n())
	}
	mode.Store("ok")
	back("503")
	// a stalled loop with the process alive: pushed at once
	mode.Store("stale")
	if out, _ := run(hz.URL); !strings.Contains(out, "sent to the phone") || n() != 5 || last()["text"] != StallText(95.2) {
		t.Fatalf("stale: %q, pushes %d", out, n())
	}
	mode.Store("ok")
	back("stale")
	// the broker down too: not sent, said so, exit 1; the next round sends it once the broker is back
	brokerDown.Store(true)
	mode.Store("stale")
	before := n()
	out, code := run(hz.URL)
	if code != 1 || !strings.Contains(out, "NOT SENT") || !strings.Contains(out, "nothing can reach the phone") || n() != before || !strings.Contains(beatWords, "could not send: NOT SENT") {
		t.Fatalf("broker down: code %d %q, heartbeat %q", code, out, beatWords)
	}
	brokerDown.Store(false)
	if out, _ := run(hz.URL); !strings.Contains(out, "sent to the phone") || n() != before+1 {
		t.Fatalf("broker back: %q", out)
	}
	mode.Store("ok")
	back("broker back")
	// a crash loop: the app answers between crashes, the restart count grows by more than 3 within the window: one push, then "back" once it stops
	before = n()
	os.WriteFile(restarts, []byte("12\n"), 0o644)
	if out, _ := run(hz.URL); !strings.Contains(out, "sent to the phone") || n() != before+1 || last()["title"] != "Factory crash loop" || !strings.Contains(last()["text"].(string), "restarted 5 times") {
		t.Fatalf("crash loop: %q, pushes %d, last %v", out, n(), last())
	}
	if out, _ := run(hz.URL); !strings.Contains(out, "already sent") || n() != before+1 {
		t.Fatalf("crash loop twice: %q", out)
	}
	clock += 601 // the window (600 s) passes with no restart
	back("crash loop")
	if !strings.Contains(last()["text"].(string), "stopped restarting") {
		t.Fatalf("crash loop over: last %v", last())
	}
}
