package main

import (
	"os"
	"path/filepath"
	"testing"
)

func lists(t *testing.T, files map[string]string) string {
	d := t.TempDir()
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(d, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestAnswers(t *testing.T) {
	d := lists(t, map[string]string{"10.91.5.list": "allowed.test\n.docs.test\n# comment\nUPPER.test.\n", "10.91.6.list": "other.test\n", "never.list": "real.test\n10.91.5.list\n"})
	for _, c := range []struct {
		line string
		want bool
	}{
		{"10.91.5.2 allowed.test -", true},
		{"10.91.5.200 allowed.test", true},
		{"10.91.5.2 denied.test -", false},
		{"10.91.6.2 allowed.test -", false}, // another run's list
		{"10.91.6.2 other.test -", true},
		{"10.91.7.2 allowed.test -", false}, // no list for that run: fail closed
		{"10.91.5.2 docs.test -", true},     // .docs.test is the name itself ...
		{"10.91.5.2 a.b.docs.test -", true}, // ... and everything below it
		{"10.91.5.2 notdocs.test -", false}, // but not a name that merely ends the same way
		{"10.91.5.2 upper.test -", true},    // case and trailing dot do not matter
		{"10.91.5.2 ALLOWED.TEST. -", true},
		{"10.91.5.2 allowed%2Etest -", true}, // squid URL-escapes
		{"10.91.5.2 comment -", false},       // a comment is not an entry
		{"", false}, {"10.91.5.2", false}, {"garbage allowed.test", false}, {"10.91.5.2 - -", false},
		{"::1 allowed.test", false}, // not IPv4
		{"10.91.5.2 ../x -", false}, {"10.91.5.2 a/b -", false},
		{"../../etc/passwd allowed.test", false}, // the list name comes from the parsed address
	} {
		if got := Allowed(d, c.line); got != c.want {
			t.Errorf("%q: got %v, want %v", c.line, got, c.want)
		}
	}
}

// The never list wins over a run's own list: an entry put into a run's list by mistake still gets ERR.
func TestNeverListWins(t *testing.T) {
	d := lists(t, map[string]string{"10.91.5.list": "real.test\nok.test\n", "never.list": "real.test\n"})
	if Allowed(d, "10.91.5.2 real.test -") {
		t.Fatal("a host on the never list was allowed because the run's list had it")
	}
	if !Allowed(d, "10.91.5.2 ok.test -") {
		t.Fatal("an ordinary host was refused")
	}
}

// A list edit takes effect at once (the file is read for every request).
func TestListEditIsImmediate(t *testing.T) {
	d := lists(t, map[string]string{"10.91.5.list": "a.test\n", "never.list": ""}) // an empty never list: a file with no entries
	if Allowed(d, "10.91.5.2 b.test -") {
		t.Fatal("b.test before the edit")
	}
	os.WriteFile(filepath.Join(d, "10.91.5.list"), []byte("a.test b.test\n"), 0o644)
	if !Allowed(d, "10.91.5.2 b.test -") {
		t.Fatal("b.test after the edit")
	}
	os.Remove(filepath.Join(d, "10.91.5.list"))
	if Allowed(d, "10.91.5.2 a.test -") {
		t.Fatal("a removed list must refuse everything")
	}
}

// An attended run's list holds the open-egress entry "*": any public host is allowed, but the never list still wins, another run's list does not carry it, and a request can never be
// for the host "*" itself (the entry is the run row's alone).
func TestOpenEgressEntryOpensOneRunAndTheNeverListStillWins(t *testing.T) {
	d := lists(t, map[string]string{"10.91.5.list": "api.model.test\n*\n", "10.91.6.list": "other.test\n", "never.list": "real.test\n.secret.test\n"})
	for _, c := range []struct {
		line string
		want bool
	}{
		{"10.91.5.2 anything.example -", true},
		{"10.91.5.2 api.model.test -", true},
		{"10.91.5.2 real.test -", false},        // the never list is checked first
		{"10.91.5.2 a.secret.test -", false},    // and covers below a domain
		{"10.91.6.2 anything.example -", false}, // a run without the entry stays walled
		{"10.91.7.2 anything.example -", false}, // no list: fail closed
		{"10.91.6.2 * -", false},
		{"10.91.5.2 * -", false}, // never a request for the star itself
	} {
		if got := Allowed(d, c.line); got != c.want {
			t.Errorf("%q: got %v, want %v", c.line, got, c.want)
		}
	}
}

// In open mode the never list still wins for a never host's subdomains, and an IP literal (v4, v6, or a numeric form squid would resolve as one) is refused: an address would sidestep the names
// the never list holds. A run's own list is not affected (it never carries an address: ParseEgress refuses it).
func TestOpenEgressRefusesAddressesAndCoversNeverSubdomains(t *testing.T) {
	d := lists(t, map[string]string{"10.91.5.list": "*\n", "10.91.6.list": "own.test\n", "never.list": "real.test\n.secret.test\n"})
	for _, c := range []struct {
		line string
		want bool
	}{
		{"10.91.5.2 public.example -", true},
		{"10.91.5.2 real.test -", false},
		{"10.91.5.2 www.real.test -", false}, // a never entry covers its subdomains in open mode
		{"10.91.5.2 a.b.real.test -", false},
		{"10.91.5.2 notreal.test -", true}, // a neighbour that only shares a suffix is not a subdomain
		{"10.91.5.2 x.secret.test -", false},
		{"10.91.5.2 93.184.216.34 -", false},     // IPv4 literal
		{"10.91.5.2 %5B2001:db8::1%5D -", false}, // IPv6 literal, bracketed as squid gives it
		{"10.91.5.2 2001:db8::1 -", false},
		{"10.91.5.2 2130706433 -", false}, // decimal form of 127.0.0.1
		{"10.91.5.2 0x7f000001 -", false},
		{"10.91.5.2 127.1 -", false},
		{"10.91.6.2 www.real.test -", false}, // control: a run without the entry, as before
	} {
		if got := Allowed(d, c.line); got != c.want {
			t.Errorf("%q: got %v, want %v", c.line, got, c.want)
		}
	}
}

// A never list that cannot be read lets nothing through, on both paths: a host the run's own list names, and a host only an open-egress "*" would let through. A missing never
// list counts as unreadable (ops/squid/install.sh makes it, the launcher writes it before any run's list): the helper never guesses that the list is empty.
func TestUnreadableNeverListRefusesBothPaths(t *testing.T) {
	for name, mk := range map[string]func(d string){
		"unreadable": func(d string) { os.Mkdir(filepath.Join(d, "never.list"), 0o755) }, // a directory: ReadFile fails, as root too
		"missing":    func(string) {},
	} {
		d := lists(t, map[string]string{"10.91.5.list": "real.test\nok.test\n", "10.91.6.list": "*\n"})
		mk(d)
		for _, line := range []string{"10.91.5.2 real.test -", "10.91.5.2 ok.test -", "10.91.6.2 real.test -", "10.91.6.2 public.example -"} {
			if Allowed(d, line) {
				t.Errorf("never list %s: %q was allowed", name, line)
			}
		}
	}
}
