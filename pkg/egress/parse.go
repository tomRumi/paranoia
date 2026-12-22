// Package egress is the product's record of where each run's traffic went: it reads the egress proxy's access log (ops/squid/squid.conf, logformat ao), attributes every line to the
// run whose network held the client address at that moment, and keeps per-run, per-host totals and the refused requests (the egress tables of migrations/0747_baseline.sql). The run page, the card page and
// the status page read those tables; nobody reads a transcript to learn what a run reached.
//
// A line is `%ts %>a %rm %ru %Ss/%>Hs [%>st %<st]`: epoch seconds, client address, method, URL (CONNECT: host:port), squid result/HTTP status, and in the product's format the bytes
// received from the run and sent to it. The CI's squid (ci/services.sh) keeps the 5-field line; its bytes are unknown, never zero.
package egress

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Line is one parsed access line.
type Line struct {
	At      time.Time // squid's %ts, whole seconds
	IP      net.IP    // IPv4 client address
	Method  string
	Host    string // CONNECT's host, or the URL's host, lower case, without the port
	Target  string // what is shown: host[:port] and path, never the query
	Result  string // squid's result code, e.g. TCP_DENIED
	Status  int    // HTTP status
	Refused bool   // the proxy refused it (an http_access deny: TCP_DENIED*); an upstream's own 403 is not a refusal
	// BytesOut is what the run sent (%>st), BytesIn what it received (%<st); -1 when the line does not carry them (the 5-field format).
	BytesOut, BytesIn int64
}

// Parse reads one access line. Anything else (squid's own messages, which podman logs mixes in from its stderr, a cut line, an IPv6 client) is an error: the caller skips and counts it.
func Parse(s string) (Line, error) {
	f := strings.Fields(s)
	if len(f) != 5 && len(f) != 7 {
		return Line{}, fmt.Errorf("%d fields, an access line has 5 or 7", len(f))
	}
	sec, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || sec <= 0 {
		return Line{}, fmt.Errorf("time %q is not epoch seconds", f[0])
	}
	ip := net.ParseIP(f[1]).To4()
	if ip == nil || strings.Contains(f[1], ":") {
		return Line{}, fmt.Errorf("client %q is not an IPv4 address", f[1])
	}
	res, code, ok := strings.Cut(f[4], "/")
	st, err := strconv.Atoi(code)
	if !ok || err != nil || res == "" {
		return Line{}, fmt.Errorf("result %q is not code/status", f[4])
	}
	l := Line{At: time.Unix(sec, 0).UTC(), IP: ip, Method: f[2], Result: res, Status: st, Refused: strings.Contains(res, "DENIED"), BytesOut: -1, BytesIn: -1}
	if l.Host, l.Target, err = target(f[2], f[3]); err != nil {
		return Line{}, err
	}
	if len(f) == 7 {
		if l.BytesOut, err = strconv.ParseInt(f[5], 10, 64); err != nil || l.BytesOut < 0 {
			return Line{}, fmt.Errorf("request size %q is not a number", f[5])
		}
		if l.BytesIn, err = strconv.ParseInt(f[6], 10, 64); err != nil || l.BytesIn < 0 {
			return Line{}, fmt.Errorf("reply size %q is not a number", f[6])
		}
	}
	return l, nil
}

// target is the host a request went to and what may be shown of it: CONNECT names host:port; any other method a URL, of which the query is dropped (it may carry a key).
func target(method, u string) (host, shown string, err error) {
	if method == "CONNECT" {
		h, _, err := net.SplitHostPort(u)
		if err != nil || h == "" {
			return "", "", fmt.Errorf("CONNECT target %q is not host:port", u)
		}
		return strings.ToLower(h), strings.ToLower(u), nil
	}
	p, err := url.Parse(u)
	if err != nil || p.Hostname() == "" {
		return "", "", fmt.Errorf("URL %q has no host", u)
	}
	return strings.ToLower(p.Hostname()), strings.ToLower(p.Host) + p.EscapedPath(), nil
}

// Window is the time a run held a network: its third octet from From until To (zero To: it still does). Octets are reused, so a client address names a run only together with a time.
type Window struct {
	Run      int64 // the run that held it, or 0
	Build    int64 // the image build that held it (migration 0681), or 0; a window has one of the two
	Octet    int
	From, To time.Time
}

// Grace is how long after a window's end a line still belongs to it: squid logs a CONNECT when its tunnel closes, which can be after the run's network was removed.
const Grace = 60 * time.Second

// Owner is who a line belongs to: a run, an image build, or neither (the zero Owner).
type Owner struct{ Run, Build int64 }

// Attribute returns the run or build whose network held the line's address when squid logged it, or the zero Owner. base is the first two octets of the run networks ("10.90").
// A window fits a line on its octet from one second before its start (squid's time is whole seconds) until Grace after its end. Of the windows that fit:
//   - one that has ended before the line (the line is in its grace: a tunnel of that run closing) wins, as squid logs a CONNECT only when it closes; two such are ambiguous: 0;
//   - else the latest started wins: a network whose end was never recorded (the app died before teardown) is overtaken by the next run on its octet, never the other way round.
func Attribute(l Line, base string, ws []Window) Owner {
	p := strings.Split(l.IP.String(), ".")
	if len(p) != 4 || p[0]+"."+p[1] != base {
		return Owner{}
	}
	oct, _ := strconv.Atoi(p[2])
	var live, tail *Window
	tails := 0
	for i := range ws {
		w := &ws[i]
		if w.Octet != oct || !w.From.Before(l.At.Add(time.Second)) || (!w.To.IsZero() && w.To.Add(Grace).Before(l.At)) {
			continue
		}
		switch {
		case !w.To.IsZero() && w.To.Before(l.At):
			tail, tails = w, tails+1
		case live == nil || w.From.After(live.From):
			live = w
		}
	}
	switch {
	case tails > 1:
		return Owner{}
	case tail != nil:
		return Owner{tail.Run, tail.Build}
	case live != nil:
		return Owner{live.Run, live.Build}
	}
	return Owner{}
}

// Logged is one line of `podman logs --timestamps`: podman's own time of the record (the collector's cursor) and the container's text.
type Logged struct {
	Stamp time.Time
	Text  string
}

// SplitLogged cuts podman's RFC 3339 stamp off a line of `podman logs --timestamps`.
func SplitLogged(s string) (Logged, bool) {
	st, rest, ok := strings.Cut(s, " ")
	if !ok {
		return Logged{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, st)
	if err != nil {
		return Logged{}, false
	}
	return Logged{Stamp: t, Text: rest}, true
}
