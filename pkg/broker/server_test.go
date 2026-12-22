package broker

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A1.1: the admin socket closes a keep-alive connection that has sat idle. A client that leaves connections open (the transport built per call that was never closed) would otherwise
// hold one descriptor each for ever.
func TestTheAdminSocketClosesAnIdleConnection(t *testing.T) {
	old := idleTimeout
	idleTimeout = 150 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a := &Admin{B: &Broker{}}
	go a.Serve(ctx, sock)
	waitSock(sock)
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	if _, err := c.Write([]byte("GET /connectors HTTP/1.1\r\nHost: admin\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := r.ReadByte(); err == nil || strings.Contains(err.Error(), "i/o timeout") {
		t.Fatalf("the idle connection was not closed by the server: %v", err)
	}
}

// Every HTTP server of the broker's processes is built by NewHTTPServer, so none lacks the idle timeout (the admin socket and the run socket did; the webhook listener did).
func TestEveryHTTPServerOfTheBrokerIsBuiltByNewHTTPServer(t *testing.T) {
	var files []string
	for _, pat := range []string{"*.go", "../../cmd/ao-broker/*.go"} {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	if len(files) < 20 {
		t.Fatalf("only %d files scanned", len(files))
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || filepath.Base(f) == "server.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "http.Server{") {
			t.Errorf("%s builds an http.Server by hand: use NewHTTPServer (server.go)", f)
		}
	}
}
