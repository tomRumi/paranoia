package tools

import (
	"sort"
	"strings"
)

// Unit is one journal read_journal may read: the systemd unit (a glob for a Postgres cluster, whose unit carries the major version), and whether it is a user unit of the app's user.
type Unit struct {
	Unit string
	User bool
}

// UnitsFor are the only journals read_journal reads, by the name the agent uses: the units an operator of Paranoia needs, which are this install's own (ops/instance.sh's names, so an
// instance such as ao-ti5 reads its own broker and not production's; TestUnitsAreTheNamesOfInstanceSh holds the two together) and the box's shared ones.
//   - inst is the install's label (AO_INSTANCE: "ao" for production, "ao-<name>" for an instance); squid is the proxy's unit name (AO_SQUID), a user unit of the app's user.
//   - the box's units (Forgejo, its two runners, the deploy units) are the same whichever install asks.
//   - Postgres is the cluster's unit, which holds its lifecycle only: the server's own log is a file under /var/log/postgresql that the app's user may not read.
func UnitsFor(inst, squid string) map[string]Unit {
	if inst == "" {
		inst = "ao"
	}
	if squid == "" {
		squid = inst + "-squid"
	}
	name := strings.TrimPrefix(inst, "ao-") // the instance's name; production's label is "ao" and has none
	suffix, bao, pg := "", "openbao", "postgresql@*-main"
	if inst != "ao" {
		suffix, bao, pg = "-"+name, "ao-bao-"+name, "postgresql@*-ao_"+name
	}
	u := map[string]Unit{
		"ao": {inst + ".service", false}, "ao-broker": {"ao-broker" + suffix + ".service", false}, "ao-squid": {squid + ".service", true},
		"ao-hms": {"ao-hms" + suffix + ".service", false}, "ao-ntfy": {"ao-ntfy" + suffix + ".service", false}, "openbao": {bao + ".service", false}, "postgres": {pg + ".service", false},
	}
	for _, box := range []string{"forgejo", "forgejo-runner", "forgejo-gates-runner", "paranoia-autodeploy", "paranoia-deploy-now"} {
		u[box] = Unit{box + ".service", false}
	}
	return u
}

// units are this server's journals (Deps.Instance, Deps.Squid).
func (s *Server) units() map[string]Unit { return UnitsFor(s.Instance, s.Squid) }

// unitNames is the sorted list of the names read_journal answers to, for a refusal's words.
func unitNames(u map[string]Unit) string {
	var n []string
	for k := range u {
		n = append(n, k)
	}
	sort.Strings(n)
	return strings.Join(n, ", ")
}
