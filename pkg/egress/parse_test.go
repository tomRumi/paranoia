package egress

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The three lines are the CI proxy's own (scout notes, aoci-squid on the CI box): the 5-field format, no sizes.
var ciSample = []string{
	"1794439152 10.91.1.98 CONNECT denied.example.invalid:443 TCP_DENIED/403",
	"1794439160 10.91.1.99 POST http://provider:18200/v1/messages? TCP_MISS/200",
	"1794439161 10.91.1.99 CONNECT denied.example.invalid:443 TCP_DENIED/403",
}

func TestTheCIProxysLinesParse(t *testing.T) {
	want := []struct {
		host, target string
		refused      bool
	}{{"denied.example.invalid", "denied.example.invalid:443", true}, {"provider", "provider:18200/v1/messages", false}, {"denied.example.invalid", "denied.example.invalid:443", true}}
	for i, s := range ciSample {
		l, err := Parse(s)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		t.Logf("%q -> at=%s ip=%s method=%s host=%s target=%s result=%s/%d refused=%v bytes out/in=%d/%d", s, l.At.Format(time.RFC3339), l.IP, l.Method, l.Host, l.Target, l.Result, l.Status, l.Refused, l.BytesOut, l.BytesIn)
		if l.Host != want[i].host || l.Target != want[i].target || l.Refused != want[i].refused || l.BytesIn != -1 || l.BytesOut != -1 {
			t.Errorf("%q -> %+v, want host %s target %s refused %v and unknown sizes", s, l, want[i].host, want[i].target, want[i].refused)
		}
	}
}

// The product's format appends the sizes at the end: what the run sent (%>st), then what it received (%<st).
func TestTheExtendedLineCarriesBytes(t *testing.T) {
	l, err := Parse("1794439160 10.90.7.3 CONNECT openrouter.ai:443 TCP_TUNNEL/200 1520 48211")
	if err != nil || l.BytesOut != 1520 || l.BytesIn != 48211 || l.Refused || l.Host != "openrouter.ai" {
		t.Fatalf("got %+v, %v", l, err)
	}
}

// A query may carry a key: it is never kept. An upstream's own 403 is not the wall's refusal.
func TestTheQueryIsDroppedAndAnUpstream403IsNoRefusal(t *testing.T) {
	l, err := Parse("1794439160 10.90.7.3 GET http://Example.com:8080/a/b?key=QUERYVALUE TCP_MISS/403 10 20")
	if err != nil || l.Target != "example.com:8080/a/b" || strings.Contains(l.Target, "QUERYVALUE") || l.Refused {
		t.Fatalf("got %+v, %v", l, err)
	}
}

// Malformed lines, squid's own messages and IPv6 clients are not access lines.
func TestWhatIsNotAnAccessLineIsRefused(t *testing.T) {
	for _, s := range []string{
		"2026/11/11 23:26:20| Accepting HTTP Socket connections at conn1383 local=[::]:3128 remote=[::] FD 11 flags=9",
		"    listening port: 3128",
		"1794439160 ::1 CONNECT a.test:443 TCP_DENIED/403",
		"1794439160 fe80::1 CONNECT a.test:443 TCP_DENIED/403",
		"1794439160 10.90.1.2 CONNECT a.test:443 TCP_DENIED",
		"1794439160 10.90.1.2 CONNECT a.test TCP_DENIED/403",
		"1794439160 10.90.1.2 GET /relative TCP_MISS/200",
		"1794439160 10.90.1.2 GET http://a.test/ TCP_MISS/200 12",
		"1794439160 10.90.1.2 GET http://a.test/ TCP_MISS/200 x 12",
		"x 10.90.1.2 GET http://a.test/ TCP_MISS/200",
		"",
	} {
		if l, err := Parse(s); err == nil {
			t.Errorf("%q parsed as %+v", s, l)
		}
	}
}

// Octets are reused: the same address belongs to the first run while its network lived and to the second after. A network whose end was never recorded is overtaken by the next run on
// its octet. An address outside the run networks, or one no network held, belongs to no run.
func TestAnAddressNamesARunOnlyWithATime(t *testing.T) {
	t0 := time.Unix(1794439000, 0).UTC()
	ws := []Window{
		{Run: 1, Octet: 7, From: t0, To: t0.Add(100 * time.Second)},
		{Run: 2, Octet: 7, From: t0.Add(200 * time.Second)},                                // no end recorded
		{Run: 3, Octet: 7, From: t0.Add(400 * time.Second), To: t0.Add(500 * time.Second)}, // later run on the same octet
		{Run: 4, Octet: 8, From: t0.Add(250*time.Second + 300*time.Millisecond)},           // opened within the logged second
	}
	at := func(sec int, ip string) Line {
		l, err := Parse(strings.Join([]string{strconv.FormatInt(t0.Unix()+int64(sec), 10), ip, "CONNECT", "a.test:443", "TCP_DENIED/403"}, " "))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, c := range []struct {
		sec  int
		ip   string
		want int64
	}{{50, "10.90.7.9", 1}, {170, "10.90.7.9", 0}, {300, "10.90.7.9", 2}, {450, "10.90.7.9", 3}, {600, "10.90.7.9", 2}, {250, "10.90.8.2", 4}, {50, "10.91.7.9", 0}, {-10, "10.90.7.9", 0}} {
		if got := Attribute(at(c.sec, c.ip), "10.90", ws); got.Run != c.want || got.Build != 0 {
			t.Errorf("%s at +%ds -> run %d, want %d", c.ip, c.sec, got, c.want)
		}
	}
}

// Squid logs a CONNECT when its tunnel closes, which can be after the run's network was removed (and its octet given to the next run). A line within Grace after a window's end
// belongs to that window's run, also when a later run already holds the octet; past the grace it belongs to whoever holds the octet then. Two ended windows that both fit are
// ambiguous: the line belongs to no run, never to a guessed one. Squid's whole seconds may sit up to one second before a window's start (skew), never more.
func TestTheTeardownLineBelongsToTheRunThatEnded(t *testing.T) {
	t0 := time.Unix(1794439000, 0).UTC()
	ws := []Window{
		{Run: 1, Octet: 9, From: t0, To: t0.Add(100 * time.Second)},
		{Run: 2, Octet: 9, From: t0.Add(110 * time.Second)}, // reuses the octet inside run 1's grace
		{Run: 3, Octet: 10, From: t0, To: t0.Add(100 * time.Second)},
		{Run: 4, Octet: 10, From: t0.Add(105 * time.Second), To: t0.Add(108 * time.Second)}, // two ended windows within one grace
		{Run: 5, Octet: 11, From: t0, To: t0.Add(100 * time.Second)},
		{Run: 6, Octet: 12, From: t0.Add(500*time.Second + 400*time.Millisecond)},
	}
	at := func(sec int, ip string) Line {
		return Line{At: t0.Add(time.Duration(sec) * time.Second), IP: net.ParseIP(ip).To4()}
	}
	for _, c := range []struct {
		name string
		sec  int
		ip   string
		want int64
	}{
		{"just after the end", 101, "10.90.11.1", 5},
		{"inside the grace", int(Grace/time.Second) + 100, "10.90.11.1", 5},
		{"past the grace", int(Grace/time.Second) + 101, "10.90.11.1", 0},
		{"inside the grace while the next run holds the octet", 120, "10.90.9.1", 1},
		{"past the grace, the next run's", int(Grace/time.Second) + 101, "10.90.9.1", 2},
		{"two ended windows fit", 109, "10.90.10.1", 0},
		{"in the next window, inside the grace of the one before", 106, "10.90.10.1", 3},
		{"squid's second before the start", 500, "10.90.12.1", 6},
		{"two seconds before the start", 499, "10.90.12.1", 0},
	} {
		if got := Attribute(at(c.sec, c.ip), "10.90", ws); got.Run != c.want || got.Build != 0 {
			t.Errorf("%s: %s at +%ds -> run %d, want %d", c.name, c.ip, c.sec, got, c.want)
		}
	}
}

// The product's own logformat line (ops/squid/squid.conf, the one the CI's squid does not use) is read from the file and a line is built in exactly its fields: a field added,
// removed or moved in the conf that the parser does not read breaks this test.
func TestALineInTheProductsLogformatParses(t *testing.T) {
	conf, err := os.ReadFile("../../ops/squid/squid.conf")
	if err != nil {
		t.Fatal(err)
	}
	var format []string
	for _, l := range strings.Split(string(conf), "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[0] == "logformat" && f[1] == "ao" {
			format = f[2:]
		}
	}
	if format == nil {
		t.Fatal("no `logformat ao` line in ops/squid/squid.conf")
	}
	sample := map[string]string{"%ts": "1794439152", "%>a": "10.90.7.5", "%rm": "CONNECT", "%ru": "openrouter.ai:443", "%Ss/%>Hs": "TCP_TUNNEL/200", "%>st": "1200", "%<st": "50000"}
	var vals []string
	for _, f := range format {
		v, ok := sample[f]
		if !ok {
			t.Fatalf("the product's logformat has the field %q, which pkg/egress does not read (format %q)", f, format)
		}
		vals = append(vals, v)
	}
	l, err := Parse(strings.Join(vals, " "))
	if err != nil {
		t.Fatalf("a line in the product's format %q: %v", format, err)
	}
	if l.Host != "openrouter.ai" || l.Status != 200 || l.BytesOut != 1200 || l.BytesIn != 50000 || l.IP.String() != "10.90.7.5" || l.At.Unix() != 1794439152 {
		t.Fatalf("a line in the product's format %q read as %+v", format, l)
	}
}

func TestPodmansStampIsCutOff(t *testing.T) {
	lg, ok := SplitLogged("2026-11-11T23:26:21.205424000Z 1794439152 10.91.1.98 CONNECT denied.example.invalid:443 TCP_DENIED/403")
	if !ok || lg.Stamp.UnixNano() != time.Date(2026, 11, 11, 23, 26, 21, 205424000, time.UTC).UnixNano() || !strings.HasPrefix(lg.Text, "1794439152 ") {
		t.Fatalf("got %+v %v", lg, ok)
	}
	if _, ok := SplitLogged("1794439152 10.91.1.98 CONNECT a:443 TCP_DENIED/403"); ok {
		t.Fatal("a line without podman's stamp was taken as stamped")
	}
}

// A format drift (lines skipped, none taken) is not cleared by a quiet pass that reads nothing: it stays until a line is actually taken (re-check finding 4).
func TestADriftStaysUntilALineIsTaken(t *testing.T) {
	u := 0
	for i, step := range []struct {
		took Took
		want int
	}{{Took{Skipped: 2}, 2}, {Took{}, 2}, {Took{Skipped: 1}, 3}, {Took{Lines: 1, Skipped: 4}, 0}, {Took{}, 0}} {
		if u = Untaken(u, step.took); u != step.want {
			t.Fatalf("pass %d (%+v): %d lines untaken, want %d", i+1, step.took, u, step.want)
		}
	}
}

// The log a recreated proxy lost starts at the cursor, or at the last read; a proxy never read successfully lost at most its runs' traffic, from the first run window on, and with
// no run window nothing: never a gap from 1970.
func TestAGapStartsAtWhatWasLastRead(t *testing.T) {
	started := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	cur, read, win := started.Add(-time.Hour), started.Add(-30*time.Minute), started.Add(-2*time.Hour)
	for name, c := range map[string]struct {
		ns           int64
		read, window *time.Time
		want         time.Time
		ok           bool
	}{
		"cursor":                    {cur.UnixNano(), &read, &win, cur, true},
		"read, cursor never moved":  {0, &read, &win, read, true},
		"never read, a run window":  {0, nil, &win, win, true},
		"never read, no run window": {0, nil, nil, time.Time{}, false},
		"cursor after the start":    {started.Add(time.Second).UnixNano(), &read, nil, time.Time{}, false},
	} {
		got, ok := GapFrom(c.ns, c.read, c.window, started)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: gap from %v (%v), want %v (%v)", name, got, ok, c.want, c.ok)
		}
	}
}

// A build's network is a window like a run's: the same line is the build's, not a run's, and the same octet-and-time rule holds.
func TestAnAddressNamesABuildWithATime(t *testing.T) {
	t0 := time.Unix(1794439000, 0).UTC()
	ws := []Window{{Build: 5, Octet: 7, From: t0, To: t0.Add(100 * time.Second)}, {Run: 2, Octet: 7, From: t0.Add(200 * time.Second)}}
	at := func(sec int) Line {
		return Line{At: t0.Add(time.Duration(sec) * time.Second), IP: net.ParseIP("10.90.7.9").To4()}
	}
	if got := Attribute(at(50), "10.90", ws); got != (Owner{Build: 5}) {
		t.Errorf("during the build: %+v", got)
	}
	if got := Attribute(at(300), "10.90", ws); got != (Owner{Run: 2}) {
		t.Errorf("after, the run that took the octet: %+v", got)
	}
}
