package broker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool that never answers has its call ended at the limit, without the shared session being closed: two hung calls overlap, and a read beside them and after them is answered.
func TestAHungToolCallIsEndedAtTheLimit(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.up.block = make(chan struct{})
	t.Cleanup(func() { close(w.up.block) })
	w.serve()
	w.b.CallLimit = 8 * time.Second // wide margins: a busy machine added more than a second to a 3 s limit (2026-12-24), and a read took more than 0.8 s (2026-12-27)
	cs := w.session("site")

	type answer struct {
		text string
		took time.Duration
	}
	got := make([]answer, 2)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i) * 4 * time.Second)
			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "x"}})
			if err != nil {
				got[i] = answer{"error: " + err.Error(), time.Since(t0)}
				return
			}
			got[i] = answer{res.Content[0].(*mcp.TextContent).Text, time.Since(t0)}
		}()
	}
	// 8.5 s: the first call is past its limit, the second still hangs until 12 s
	time.Sleep(8500 * time.Millisecond)
	read := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond) // less than the hung call has left, so a read that waited for it fails
		defer cancel()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_page"})
		if err != nil || res.IsError {
			t.Fatalf("a read beside the hung calls: %v %+v", err, res)
		}
	}
	read()
	wg.Wait()
	read()
	for i, a := range got {
		for _, want := range []string{"update_page", "site", "8s", "UNKNOWN"} {
			if !strings.Contains(a.text, want) {
				t.Errorf("call %d: %q does not say %q", i, a.text, want)
			}
		}
		if a.took > 11*time.Second { // one after the other the second would take 12 s
			t.Errorf("call %d was answered after %s, with a limit of 8s", i, a.took)
		}
	}
	var sent, unknown int
	if err := w.pool.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE status='sent'), count(*) FILTER (WHERE status='unknown') FROM ao.tool_calls WHERE run_id=$1 AND tool='update_page'`, w.runID).Scan(&sent, &unknown); err != nil {
		t.Fatal(err)
	}
	if sent != 0 || unknown != 2 {
		t.Fatalf("rows: %d sent, %d unknown, want 0 and 2", sent, unknown)
	}
}

// The limit covers connecting too: a server that accepts the connection and then says nothing does not hold the call.
func TestTheLimitCoversConnectingToTheServer(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	w.b.CallLimit = 2 * time.Second
	w.session("site") // the run's gateway lists its tools
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(hung.Close)
	t.Cleanup(func() { close(release) })
	w.b.mu.Lock()
	g := w.b.runs[w.key].gateway("site")
	w.b.mu.Unlock()
	g.mu.Lock()
	g.dropUpstream()
	g.sg.URL = hung.URL
	g.mu.Unlock()

	t0 := time.Now()
	res, err := g.callHandler("get_page", "read")(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_page"}})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"get_page", "site", "2s", "not made"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q does not say %q", text, want)
		}
	}
	// go-sdk tidies up a failed connect with steps of 5 s each against the silent server; the harness waits 60 s beyond the limit
	if took := time.Since(t0); took > 17*time.Second {
		t.Errorf("answered after %s, with a limit of 2s (a busy server can cause this)", took)
	}
}
