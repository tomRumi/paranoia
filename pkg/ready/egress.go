package ready

import (
	"context"
	"encoding/json"
	"fmt"

	"agent_orchestrator/pkg/domain/environment"
)

// EgressHosts is the ONE rule for a run's egress list (design 6.3, M3 §4.5 Q1): the hosts of the env version's egress JSON whose allowed_in covers the run's mode ("both", the
// mode itself, or unset), then the run's provider's hosts (ProviderHosts) that the env does not already list. The provider is the agent's choice (D-1), not the project's, so a
// run reaches its own model provider without the environment listing it. The launcher writes this list for the proxy (cmd/ao hostsOf) and holds every host of it to the never
// list (launcher.CheckHosts); the host check asks the same never list about the provider's hosts. An env that already lists the provider's host gives the very list it gave
// before Q1: the env's order, nothing added.
func EgressHosts(raw []byte, mode string, provider []string) ([]string, error) {
	var rows []environment.EgressRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	var out []string
	for _, u := range environment.EgressList(rows, mode, environment.Provider{Hosts: provider}) {
		if u.Host == environment.OpenEgress { // never from an env row (the form refuses it): only the run's own row opens egress (cmd/ao hostsOf)
			continue
		}
		out = append(out, u.Host)
	}
	return out, nil
}

// ProviderHosts is the rule for what a run of a provider may reach for its model; its one owner is pkg/domain/environment (ProviderHosts).
func ProviderHosts(recorded []string, baseURL string) []string {
	return environment.ProviderHosts(recorded, baseURL)
}

// HostSyntax is the host-name rule of egress and never lists; its one owner is pkg/domain/environment (HostSyntax).
func HostSyntax(h string) bool { return environment.HostSyntax(h) }

// NeverHosts is the ONE reader of the never list (setting egress_never_hosts: the hosts no run may ever reach, whatever an env says). A missing or unreadable row is an error and not an empty
// list, because an unreadable never list must stop a start and not quietly lift the wall. The run start, the env editor and the Settings screen read it here.
func NeverHosts(ctx context.Context, q Querier) ([]string, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='egress_never_hosts'`).Scan(&raw); err != nil {
		return nil, fmt.Errorf("the setting egress_never_hosts cannot be read (%w): no run starts without it", err)
	}
	var h []string
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, fmt.Errorf("the setting egress_never_hosts is not a list of host names: %w", err)
	}
	return h, nil
}

// NeverHit is the never-list rule (launcher.CheckHosts holds every run and build to it); its one owner is pkg/domain/environment (NeverHit).
func NeverHit(host string, never []string) (string, bool) { return environment.NeverHit(host, never) }

// sameHost compares two host names as host names; its one owner is pkg/domain/environment (SameHost).
func sameHost(a, b string) bool { return environment.SameHost(a, b) }
