// Command aclhelper is squid's external ACL helper for the egress wall (design 6.3). Squid asks it, per request, "<client ip> <host>" and it answers OK
// or ERR: OK when the run that owns that client address may reach that host. The run is the client's /24 (one network per run), and its list of hosts is the file
// <dir>/<a.b.c>.list, written by the launcher before the run starts and removed when it ends. The files are read per request, so a list edit takes effect at
// once and squid is never reconfigured (S7: a reconfigure per run dropped 5 of 400 requests, a list edit dropped none).
//
// Protocol, from squid's own documentation (external_acl_type): one request per line, one answer per line, OK or ERR; with the format "%>a %>rd" the line is
// "<client address> <request domain> -" (squid appends %DATA, which is "-" when the acl has no arguments). Values are URL-escaped by squid.
// Fail closed: anything unreadable, unknown or malformed is ERR.
package main

import (
	"bufio"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: aclhelper <lists dir>")
		os.Exit(2)
	}
	dir := os.Args[1]
	in := bufio.NewScanner(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	for in.Scan() {
		if Allowed(dir, in.Text()) {
			out.WriteString("OK\n")
		} else {
			out.WriteString("ERR\n")
		}
		out.Flush() // squid waits for the answer: one line per line, at once
	}
}

// Allowed answers one request line. It is a function so it can be tested without squid.
func Allowed(dir, line string) bool {
	f := strings.Fields(line)
	if len(f) < 2 {
		return false
	}
	ip, err := netip.ParseAddr(f[0])
	if err != nil || !ip.Is4() { // the list name is built from the PARSED address, never from the text squid sent: no path can be smuggled in
		return false
	}
	host, err := url.PathUnescape(f[1])
	if err != nil {
		return false
	}
	host = normalise(host)
	if host == "" || host == "-" || strings.ContainsAny(host, "/\\ \t*") {
		return false
	}
	// the never list: hosts no run may ever reach, whatever its own list says (the real site: design 6.3). Read once, for both paths below: unreadable or missing, nothing
	// passes (the launcher writes it before any run's list; an empty list is a file with no entries, never a file that is not there).
	never, err := os.ReadFile(dir + "/never.list")
	if err != nil || inList(never, host) {
		return false
	}
	b := ip.As4()
	list := fmt.Sprintf("%s/%d.%d.%d.list", dir, b[0], b[1], b[2])
	if listed(list, host) {
		return true
	}
	// open: a run with open egress (pkg/domain/environment OpenEgress). Beyond the exact never match above, its never entries also cover their subdomains, and an address of any form is refused: only
	// names are open, so the never list (names) cannot be sidestepped by the address behind one.
	return open(list) && !addressLike(host) && !underNever(never, host)
}

// addressLike: the host is an IP literal (v4 or v6, bracketed or not) or a numeric form a resolver reads as one (decimal 2130706433, hex 0x7f000001, short 127.1): a name whose last label is
// all digits or starts with 0x is not a public name.
func addressLike(host string) bool {
	h := strings.Trim(host, "[]")
	if _, err := netip.ParseAddr(h); err == nil || strings.Contains(h, ":") {
		return true
	}
	last := h[strings.LastIndexByte(h, '.')+1:]
	if strings.HasPrefix(last, "0x") {
		return true
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}

// underNever: the host is a never entry, or a name below one (www.real.test under real.test); a leading dot on the entry means the same.
func underNever(never []byte, host string) bool {
	for _, ln := range strings.Split(string(never), "\n") {
		if i := strings.IndexByte(ln, '#'); i >= 0 {
			ln = ln[:i]
		}
		for _, e := range strings.Fields(ln) {
			e = strings.TrimPrefix(normalise(e), ".")
			if e != "" && (host == e || strings.HasSuffix(host, "."+e)) {
				return true
			}
		}
	}
	return false
}

// open: does the run's list hold the open-egress entry, a line of exactly "*"? Only the launcher writes it, for the run row's own say (an env row cannot: HostSyntax refuses the star).
func open(file string) bool {
	b, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	for _, ln := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(ln) == "*" {
			return true
		}
	}
	return false
}

func normalise(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// listed: is host in the file? A file that cannot be read lists nothing (a run's list: no list, no egress).
func listed(file, host string) bool {
	b, err := os.ReadFile(file)
	return err == nil && inList(b, host)
}

// inList: is host in the list? One entry per word. "example.com" is that host only; ".example.com" is example.com and every name below it, as squid's own dstdomain.
func inList(b []byte, host string) bool {
	for _, ln := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(ln, '#'); i >= 0 {
			ln = ln[:i]
		}
		for _, e := range strings.Fields(ln) {
			e = normalise(e)
			if e == host || (strings.HasPrefix(e, ".") && (host == e[1:] || strings.HasSuffix(host, e))) {
				return true
			}
		}
	}
	return false
}
