package broker

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// openFDs is the number of file descriptors this process holds now.
func openFDs(t *testing.T) int {
	t.Helper()
	es, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc/self/fd: ", err)
	}
	return len(es)
}

// maxFDGrowth is the room a loop of calls gets: a bounded pool of kept-alive connections (two per socket, both ends in this process), nothing that scales with the number of calls.
const maxFDGrowth = 10

// 2026-12-12: `ao serve` held 104,095 sockets and ao-broker 104,089 after 27 days, because every call to a broker socket built its own http.Transport and never closed it, so each call's
// kept-alive connection stayed open at both ends for good. Every call through the admin client and the opener must reuse one bounded pool: the descriptor count after 200 rounds of calls
// stays within a handful of where it started. Fails on the code that built a transport per call.
func TestCallsToTheAdminSocketDoNotLeakConnections(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/connectors", "/secrets/meta":
			w.Write([]byte(`[]`))
		case "/notify":
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`ok`))
		}
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	ctx := context.Background()
	c, o := AdminClient{Sock: sock}, &Opener{Admin: sock}
	round := func() {
		if err := c.WriteSecret(ctx, "a", "b"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Installed(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := c.NotifyStatus(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := c.SecretMeta(ctx); err != nil {
			t.Fatal(err)
		}
		if err := o.Up(ctx); err != nil {
			t.Fatal(err)
		}
		if b, err := o.Redact(ctx, "run", []byte("text")); err != nil || !bytes.Equal(b, []byte("ok")) {
			t.Fatalf("redact: %q %v", b, err)
		}
	}
	round()
	before := openFDs(t)
	for i := 0; i < 200; i++ {
		round()
	}
	if grew := openFDs(t) - before; grew >= maxFDGrowth {
		t.Fatalf("1200 calls to one socket left %d more descriptors open (limit %d): a connection is kept per call, not shared", grew, maxFDGrowth)
	}
}

// The same for the recall at the start of a run, which goes through the run's own socket. Needs the database: NOT SEEN on the Mac.
func TestRecallsDoNotLeakConnections(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	mb.recallAnswer = "[memory note #ab12cd34 unverified] page/home: the logo is an svg"
	w.serve()
	o := &Opener{Pool: w.pool}
	sp := contract.WakeSpec{RunKey: w.key}
	ask := func() {
		t.Helper()
		if _, err := w.pool.Exec(context.Background(), `UPDATE ao.runs SET recall_status=NULL, recall_md=NULL WHERE run_key=$1`, w.key); err != nil {
			t.Fatal(err)
		}
		if err := o.Recall(context.Background(), sp, w.dir); err != nil {
			t.Fatal(err)
		}
		if got := w.q(`(SELECT recall_status FROM ao.runs WHERE id=$1)`, w.runID); !strings.HasPrefix(got, "ok") {
			t.Fatalf("recall_status = %q", got)
		}
	}
	ask()
	before := openFDs(t)
	for i := 0; i < 30; i++ {
		ask()
	}
	if grew := openFDs(t) - before; grew >= maxFDGrowth {
		t.Fatalf("30 recalls left %d more descriptors open (limit %d)", grew, maxFDGrowth)
	}
}
