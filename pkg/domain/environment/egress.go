package environment

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// The modes an egress row is allowed in (env_versions.egress allowed_in): read-only runs, read-write runs, or both.
const (
	EgressRO   = "ro"
	EgressRW   = "rw"
	EgressBoth = "both"
)

// EgressRow is one host of an environment's egress list (env_versions.egress), with the mode of the runs that may reach it.
type EgressRow struct {
	Host      string `json:"host"`
	AllowedIn string `json:"allowed_in"`
}

// OpenEgress is the entry that opens a run's egress to any public host (the never list still holds, and so do the proxy's private-address and port rules). Only the run's own row
// produces it (cmd/ao hostsOf, for runs.attended); no environment row can: HostSyntax refuses the star, so ParseEgress does and an env's list never carries it.
const OpenEgress = "*"

// HostSyntax is the ONE rule for what may stand as a host name in an egress list and in the never list: not empty, no space, slash or hash, no port or star (the proxy
// matches names, and a port or a pattern would be misread), plain ASCII.
func HostSyntax(h string) bool {
	return h != "" && !strings.ContainsAny(h, " \t\r\n/\\#:*") && strings.IndexFunc(h, func(r rune) bool { return r > 127 }) < 0
}

// NeverHit is the ONE never-list rule (the real site is read-only for every run): host may not reach a name a never entry names, nor be reached by one. "example.org" is
// that host; ".example.org" is that host and every name below it; so an entry that covers a never host, or sits under a never domain, is a hit. Case and a final dot do not
// matter. It returns the never entry hit.
func NeverHit(host string, never []string) (string, bool) {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, n := range never {
		if k := strings.ToLower(strings.TrimSuffix(n, ".")); covers(h, k) || covers(k, h) {
			return n, true
		}
	}
	return "", false
}

// covers: does entry a reach the name (or every name) b names?
func covers(a, b string) bool {
	if !strings.HasPrefix(a, ".") {
		return a == b
	}
	base, h := a[1:], strings.TrimPrefix(b, ".")
	return h == base || strings.HasSuffix(h, "."+base)
}

// ParseEgress reads the egress list as the form types it, one "host mode" per line, and refuses in words what the proxy would misread or what must never be reachable. A
// leading dot (.example.org) means that host and every name below it, so it must name a domain (not a bare .org) and must not cover, or sit under, a never-list host.
func ParseEgress(text string, never []string) ([]EgressRow, error) {
	rows, seen := []EgressRow{}, map[string]bool{}
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		fs := strings.Fields(line)
		if len(fs) == 0 {
			continue
		}
		if len(fs) != 2 || (fs[1] != EgressRO && fs[1] != EgressRW && fs[1] != EgressBoth) {
			return nil, fmt.Errorf("Egress line %d (%q): write the host, then ro, rw or both. Every line needs its mode.", i+1, strings.TrimSpace(line))
		}
		host, mode := fs[0], fs[1]
		if !HostSyntax(host) {
			return nil, fmt.Errorf("Egress line %d: %q is not a host name (letters, digits, dots and dashes only; no port, no star, no slash).", i+1, host)
		}
		key := strings.ToLower(strings.TrimSuffix(host, "."))
		if _, err := netip.ParseAddr(strings.TrimPrefix(key, ".")); err == nil {
			return nil, fmt.Errorf("Egress line %d: %s is an IP address. Name the host; an address would sidestep the never list.", i+1, host)
		}
		if strings.HasPrefix(key, ".") && !strings.Contains(key[1:], ".") {
			return nil, fmt.Errorf("Egress line %d: %s would cover a whole top-level domain. Name a domain below it, like .example.org.", i+1, host)
		}
		if n, hit := NeverHit(key, never); hit {
			return nil, fmt.Errorf("Host %s is on no list, ever (the real site is read-only for every run; it is, covers or sits under %s). Remove it.", host, n)
		}
		if seen[key] {
			return nil, fmt.Errorf("Host %s is listed twice. Give it one line with one mode.", host)
		}
		seen[key] = true
		rows = append(rows, EgressRow{host, mode})
	}
	return rows, nil
}

// EgressText is the list the way the form types it: one host per line, then its mode (an unset mode is both).
func EgressText(rows []EgressRow) string {
	var b strings.Builder
	for _, r := range rows {
		m := r.AllowedIn
		if m == "" {
			m = EgressBoth
		}
		b.WriteString(r.Host + " " + m + "\n")
	}
	return strings.TrimSpace(b.String())
}

// Provider is the model provider of a run, as its egress list needs it: the name for the words, and the hosts (ProviderHosts) its runs reach for the model.
type Provider struct {
	Name  string
	Hosts []string
}

// EgressUse is one host a run may reach, with the mode of the runs that may (ro, rw or both) and why: the environment lists it, or the agent's provider needs it.
type EgressUse struct {
	Host string `json:"host"`
	Mode string `json:"mode"`
	Why  string `json:"why"`
}

// WhyEgressEnv is the reason of a host the environment lists.
const WhyEgressEnv = "the environment lists it"

// WhyProviderHost is the reason of a host that only the agent's provider needs.
func WhyProviderHost(provider string) string {
	if provider == "" {
		return "added because the agent's provider needs it"
	}
	return "added because the agent's provider is " + provider
}

// EgressList is the ONE rule for a run's egress list (design 6.3, M3 4.5 Q1): the hosts of the environment's rows whose mode covers the run's mode ("both", the mode itself, or
// unset), then the provider's hosts that the environment does not already list. The agent chooses its provider (D-1), so a run reaches its own model provider without the environment
// listing it. The never list is not applied here: the launcher and the proxy hold every host of it to that list.
func EgressList(rows []EgressRow, mode string, prov Provider) []EgressUse {
	var out []EgressUse
	for _, r := range rows {
		if r.AllowedIn == EgressBoth || r.AllowedIn == mode || r.AllowedIn == "" {
			m := r.AllowedIn
			if m == "" {
				m = EgressBoth
			}
			out = append(out, EgressUse{Host: strings.TrimSpace(r.Host), Mode: m, Why: WhyEgressEnv})
		}
	}
	for _, h := range prov.Hosts {
		if !slices.ContainsFunc(out, func(x EgressUse) bool { return SameHost(x.Host, h) }) {
			out = append(out, EgressUse{Host: h, Mode: EgressBoth, Why: WhyProviderHost(prov.Name)})
		}
	}
	return out
}

// ProviderHosts is the ONE rule for what a run of a provider may reach for its model: the hosts recorded on the provider (providers.egress_hosts: its module's egress_hosts and base
// URL's host, as the Model providers page added it) and its base URL's host when that is https (a plain http provider, the fake, is reached with no CONNECT and needs no host).
// recorded nil is a row from before migration 0728: its base URL's host alone.
func ProviderHosts(recorded []string, baseURL string) []string {
	out := slices.Clone(recorded)
	if u, err := url.Parse(baseURL); err == nil && u.Scheme == "https" && u.Hostname() != "" && !slices.ContainsFunc(out, func(x string) bool { return SameHost(x, u.Hostname()) }) {
		out = append(out, u.Hostname())
	}
	return out
}

// SameHost compares two host names as host names: case and a final dot do not matter.
func SameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}
