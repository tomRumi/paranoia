package broker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A2.3: the gateway never follows a redirect of a back end: the second host would get the server's credential and the run header without the never-list check that dialServer made
// for the first. The second server sees no request at all.
func TestTheGatewayDoesNotFollowARedirectOfABackEnd(t *testing.T) {
	var hits atomic.Int32
	var mu sync.Mutex
	var auth []string
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization")+"|"+r.Header.Get(RunHeader))
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	w := newWorld(t, opts{mode: "ro"})
	w.serve()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var refused atomic.Int32
	cs, err := w.b.dialServer(ctx, ServerGrant{Name: "site", URL: first.URL + "/mcp"}, 7, &refused)
	if err == nil {
		cs.Close()
		t.Fatal("the connection through a redirect succeeded")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the redirect target got %d requests (%v), want none", n, auth)
	}
}
