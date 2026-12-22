package core

import (
	"agent_orchestrator/pkg/store"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A stranger's failures do not lock the owner out: the limiter's key is the login at one address. The same address is stopped, before the password is hashed.
func TestSignInLimitIsPerLoginAndAddress(t *testing.T) {
	l := newLimiter(5, time.Minute)
	for i := 0; i < 5; i++ {
		if ok, _ := l.take(signInKey("Owner", "100.64.0.1")); !ok {
			t.Fatalf("attempt %d was refused", i+1)
		}
	}
	if ok, wait := l.take(signInKey("owner", "100.64.0.1")); ok || wait <= 0 {
		t.Fatalf("the sixth attempt from the same address passed (%v, %v)", ok, wait)
	}
	if ok, _ := l.take(signInKey("owner", "100.64.0.2")); !ok {
		t.Fatal("five failures from one address lock the login at another")
	}
}

// Attempts at once are counted before the hash: no more than max of them get to it. An attempt given back (a right password) leaves no trace, and keys nobody asks for again are dropped.
func TestAttemptsAtOnceAreCountedOnce(t *testing.T) {
	l := newLimiter(5, time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }
	var passed atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if ok, _ := l.take("k"); ok {
				passed.Add(1)
			}
		})
	}
	wg.Wait()
	if passed.Load() != 5 {
		t.Fatalf("%d of 50 attempts at once passed a limit of 5", passed.Load())
	}
	l.give("k")
	if ok, _ := l.take("k"); !ok {
		t.Fatal("an attempt given back still counts")
	}
	now = now.Add(2 * time.Minute)
	l.take("other")
	if len(l.hits) != 1 {
		t.Fatalf("%d keys are kept after the window, want only the new one", len(l.hits))
	}
}

// Password hashes at once are bounded, whatever the number of sign-ins: a waiting one that gets no turn in time is told so, not hashed.
func TestPasswordHashesAtOnceAreBounded(t *testing.T) {
	g := newHashGate(2, 20*time.Millisecond)
	r := httptest.NewRequest("POST", "/login", nil)
	a, b := g.enter(r.Context()), g.enter(r.Context())
	if !a || !b {
		t.Fatal("the first two were refused")
	}
	if g.enter(r.Context()) {
		t.Fatal("a third hash runs beside two")
	}
	g.leave()
	if !g.enter(r.Context()) {
		t.Fatal("a free place was refused")
	}
}

// The session cookie is Secure exactly when the browser came over https: directly, or through the proxy on this machine that says so. A direct caller's header is not believed.
func TestHTTPSIsReadFromHowTheRequestCame(t *testing.T) {
	for _, c := range []struct {
		remote, proto string
		want          bool
	}{{"127.0.0.1:5000", "https", true}, {"127.0.0.1:5000", "http", false}, {"127.0.0.1:5000", "", false}, {"192.0.2.7:5000", "https", false}} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if got := OverHTTPS(r); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// Through POST /login: five wrong passwords from one address stop that address, not the login at another, and the cookie is Secure only when the proxy on this machine says https.
func TestLoginPostLimitsPerAddressAndMarksTheCookie(t *testing.T) {
	s, _, _, fr := firstRunServer(t)
	hash, err := HashPassword("a long enough password")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPassword(context.Background(), fr.DB, "owner", "owner", hash); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	post := func(ip, pw, proto string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"login": {"owner"}, "password": {pw}}.Encode()))
		r.RemoteAddr = "127.0.0.1:4000"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-Forwarded-For", ip)
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for i := 0; i < 5; i++ {
		if w := post("100.64.0.9", "wrong password here", ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d", i+1, w.Code)
		}
	}
	if w := post("100.64.0.9", "a long enough password", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth try from the same address: %d, want 429", w.Code)
	}
	w := post("100.64.0.10", "a long enough password", "https")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("the right password from another address: %d", w.Code)
	}
	if c := sessionCookie(w); c == nil || !c.Secure {
		t.Fatalf("over https the session cookie is not Secure: %+v", c)
	}
	if c := sessionCookie(post("100.64.0.11", "a long enough password", "")); c == nil || c.Secure {
		t.Fatalf("without https the cookie must not be Secure (it would never come back): %+v", c)
	}
}

func sessionCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}

// A caller that names a new address with every try (a loopback peer writes its own X-Forwarded-For) is stopped by the login's limit from anywhere, and a refused try leaves no count behind.
func TestANewAddressPerTryDoesNotPassTheLimit(t *testing.T) {
	s := New(nil, 0)
	passed := 0
	for i := range 300 {
		if _, _, ok := s.admit("owner", fmt.Sprint("198.51.100.", i)); ok {
			passed++
		}
	}
	if passed != 100 {
		t.Fatalf("%d of 300 tries at one login passed, want the limit of 100", passed)
	}
	if n := len(s.byLogin.hits); n != 100 {
		t.Fatalf("%d addresses are counted, want the 100 that passed", n)
	}
	if giveBack, _, ok := s.admit("other", "203.0.113.5"); !ok {
		t.Fatal("another login is stopped as well")
	} else {
		giveBack()
	}
	if len(s.byName.hits) != 1 {
		t.Fatal("a try given back still counts")
	}
}
