package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters (OWASP second choice: 19 MiB is the floor; we use 64 MiB, 2 passes).
const (
	argonTime    = 2
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// HashPassword returns a PHC string: $argon2id$v=19$m=..,t=..,p=..$salt$hash
func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	h := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(h)), nil
}

// VerifyPassword checks pw against a PHC string in constant time.
func VerifyPassword(pw, phc string) bool {
	p := strings.Split(phc, "$")
	if len(p) != 6 || p[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var th uint8
	if _, err := fmt.Sscanf(p[3], "m=%d,t=%d,p=%d", &m, &t, &th); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(p[4])
	want, err2 := base64.RawStdEncoding.DecodeString(p[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, th, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash is verified when the login does not exist, so timing does not tell.
var dummyHash, _ = HashPassword("not-a-real-password")

// NewToken returns a random session token (sent to the browser) and its sha256 (stored).
func NewToken() (token, sum string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, TokenSum(token), nil
}

// TokenSum is the stored form of a token.
func TokenSum(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

// limiter counts attempts per key inside a window. In memory on purpose: a restart resets it (design 3). An attempt is counted before its password is looked at, so attempts at once cannot
// pass the limit together; a right password gives its attempt back.
type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
	swept  time.Time
	now    func() time.Time
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, hits: map[string][]time.Time{}, now: time.Now}
}

// signInKey is one login at one address: a stranger's failures never lock the owner out at another address.
func signInKey(login, ip string) string { return strings.ToLower(login) + "\x00" + ip }

// admit counts one sign-in attempt on all three limits (this login at this address, the address, the login from anywhere) or on none. giveBack takes it off again: it was no failure. The
// limit from anywhere is high: it stops a caller that changes its address with every try, and a stranger reaches it only from several addresses (30 tries each).
func (s *Server) admit(login, ip string) (giveBack func(), wait time.Duration, ok bool) {
	type count struct {
		l   *limiter
		key string
	}
	var taken []count
	giveBack = func() {
		for _, c := range taken {
			c.l.give(c.key)
		}
	}
	for _, c := range []count{{s.byLogin, signInKey(login, ip)}, {s.byIP, "ip:" + ip}, {s.byName, strings.ToLower(login)}} {
		if ok, wait = c.l.take(c.key); !ok {
			giveBack()
			return giveBack, wait, false
		}
		taken = append(taken, c)
	}
	return giveBack, 0, true
}

// take counts one attempt of key, or refuses it and says how long until one is free.
func (l *limiter) take(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep()
	h := l.prune(key)
	if len(h) >= l.max {
		return false, h[0].Add(l.window).Sub(l.now())
	}
	l.hits[key] = append(h, l.now())
	return true, 0
}

// give takes back the newest attempt of key: it was no failure.
func (l *limiter) give(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h := l.prune(key); len(h) > 1 {
		l.hits[key] = h[:len(h)-1]
	} else {
		delete(l.hits, key)
	}
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

// sweep drops, once per window, the keys nobody asked for again.
func (l *limiter) sweep() {
	if l.now().Sub(l.swept) < l.window {
		return
	}
	l.swept = l.now()
	for k := range l.hits {
		l.prune(k)
	}
}

func (l *limiter) prune(key string) []time.Time {
	cut := l.now().Add(-l.window)
	h := l.hits[key]
	i := 0
	for i < len(h) && h[i].Before(cut) {
		i++
	}
	h = h[i:]
	if len(h) == 0 {
		delete(l.hits, key)
	}
	return h
}

// hashGate bounds the password hashes that run at once (each takes argonMemory): a sign-in waits its turn for a moment and is refused when there is none.
type hashGate struct {
	slots chan struct{}
	wait  time.Duration
}

func newHashGate(n int, wait time.Duration) *hashGate {
	return &hashGate{slots: make(chan struct{}, n), wait: wait}
}

func (g *hashGate) enter(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, g.wait)
	defer cancel()
	select {
	case g.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (g *hashGate) leave() { <-g.slots }

const minPassword = 12

var errBadPassword = errors.New("The password must be at least 12 characters")

// CheckNewPassword is the only password policy: length.
func CheckNewPassword(pw string) error {
	if len(pw) < minPassword {
		return errBadPassword
	}
	return nil
}
