package environment

import (
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// Target is one of a project's targets (ao.project_targets) as Compose needs it: a system outside Paranoia that the project's agents work on, reached through one tool server.
type Target struct {
	Name      string
	Server    int64  // the tool server (Server.ID) the target is reached by
	MayChange bool   // agents may change it (an rw step gets rw); false: they only read it, whatever the step's mode
	Address   string // the server's address, for the host the run may reach ("" for a server started inside the run)
}

// TargetUse is one target of a plan: the server a run reaches it by and the access the run has there.
type TargetUse struct {
	ID     int64  `json:"id"` // the tool server
	Name   string `json:"name"`
	Access string `json:"access"` // AccessRW or AccessRO
}

// The access a run has on a target.
const (
	AccessRW = "rw"
	AccessRO = "ro"
)

// TargetAccess is the ONE rule of a run's access on a target: the step's mode narrowed by the target. Only an rw step on a target the agents may change is rw.
func TargetAccess(mode string, mayChange bool) string {
	if mode == "rw" && mayChange {
		return AccessRW
	}
	return AccessRO
}

// WhyTarget is the reason for a server a project's target is reached by, for the node that names the slot TargetSlot.
func WhyTarget(target, node string) string { return "target " + target + " of node " + node }

// WhyTargetHost is the reason of a host that only a target needs.
func WhyTargetHost(target string) string {
	return "added because the project's target " + target + " is there"
}

// WhySessionTarget is the reason for a server a project's target is reached by, in a session about the project.
func WhySessionTarget(target string) string { return "target " + target + " of the session's project" }

// namesTarget says whether the run's own node lists the slot TargetSlot, or the run is a session about the project: only then does the run get the project's targets.
func namesTarget(in Inputs) bool {
	if in.Session {
		return true
	}
	for _, n := range in.Workflow {
		if n.ID == in.Node {
			for _, s := range n.Slots {
				if s == TargetSlot {
					return true
				}
			}
		}
	}
	return false
}

// slotTargets are the targets a node that names the slot TargetSlot gets: every target of the project whose server exists, in the project's order. Tools gives their servers.
func slotTargets(in Inputs) []Target {
	if !namesTarget(in) {
		return nil
	}
	var out []Target
	for _, t := range in.Targets {
		if _, ok := in.Servers[t.Server]; ok {
			out = append(out, t)
		}
	}
	return out
}

// grantedTargets are the project's targets whose server the run is given, by the slot or any other way (the environment lists it): each is held to the target's access, wherever
// the run has its server from.
func grantedTargets(in Inputs, tools []ToolUse) []Target {
	var out []Target
	for _, t := range in.Targets {
		if slices.ContainsFunc(tools, func(u ToolUse) bool { return u.ID == t.Server }) {
			out = append(out, t)
		}
	}
	return out
}

func targetUses(in Inputs, tools []ToolUse) []TargetUse {
	var out []TargetUse
	for _, t := range grantedTargets(in, tools) {
		out = append(out, TargetUse{ID: t.Server, Name: t.Name, Access: TargetAccess(in.Mode, t.MayChange)})
	}
	return out
}

// TargetHost is the host a target's address names, lower case; "" for an address that cannot be read and for an IP address (the egress list names hosts, as ParseEgress holds).
func TargetHost(address string) string {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(h); err == nil {
		return ""
	}
	return h
}

// targetEgress are the hosts of the run's targets that the egress list does not name yet, each with the reason.
func targetEgress(in Inputs, tools []ToolUse, have []EgressUse) []EgressUse {
	var out []EgressUse
	for _, t := range grantedTargets(in, tools) {
		h := TargetHost(t.Address)
		if h == "" {
			continue
		}
		listed := func(x EgressUse) bool { return SameHost(x.Host, h) }
		if !containsFunc(have, listed) && !containsFunc(out, listed) {
			out = append(out, EgressUse{Host: h, Mode: EgressBoth, Why: WhyTargetHost(t.Name)})
		}
	}
	return out
}

func containsFunc(l []EgressUse, f func(EgressUse) bool) bool {
	for _, x := range l {
		if f(x) {
			return true
		}
	}
	return false
}
