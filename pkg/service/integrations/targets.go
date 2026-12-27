package integrations

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// Targets is the service behind a project's Targets tab: what the project's agents work on (design v3 "Targets"), each reached by one MCP server. A target is added together with
// its server (project-scoped, so the Tool servers list shows it as the project's) in one unit, edited, checked and removed here; the server's own rules are ToolServers'.
type Targets struct {
	UoW     integrations.UnitOfWork
	Servers *ToolServers
}

// TargetsHref is the project's Targets tab.
func TargetsHref(project string) string { return "/projects/" + project + "/targets" }

// List is the project's targets by name, each with its server (tools classed, last check, sign-in).
func (s *Targets) List(ctx context.Context, project string) ([]integrations.Target, error) {
	return s.UoW.Read().Targets().List(ctx, project)
}

// Get is one target of the project.
func (s *Targets) Get(ctx context.Context, project, name string) (integrations.Target, error) {
	return s.UoW.Read().Targets().Get(ctx, project, name)
}

// ProjectConnector is the connector of the project, which takes its restore points and publishes (projects.connector; "" none): the Targets tab shows it, read-only.
func (s *Targets) ProjectConnector(ctx context.Context, project string) (string, error) {
	pc, err := s.UoW.Read().CodeHosts().Project(ctx, project)
	return pc.Connector, err
}

// CredentialChoices are the tool credentials the sign-in picker offers a target of the project: the global ones and the project's own (ToolServers.Save holds the pick to it).
func (s *Targets) CredentialChoices(ctx context.Context) ([]integrations.Credential, error) {
	return s.Servers.CredentialChoices(ctx)
}

var nonServerName = regexp.MustCompile(`[^a-z0-9_]+`)

// ServerNameFor is the name of the MCP server made with a target: "<project>_<target>" as a server name takes it (lower case letters, digits and underscores, at most 40; agents see
// it as mcp__<name>__<tool>).
func ServerNameFor(project, target string) string {
	n := nonServerName.ReplaceAllString(strings.ToLower(project+"_"+target), "_")
	if len(n) > 40 {
		n = n[:40]
	}
	return strings.Trim(n, "_")
}

// Add makes the target and the HTTP MCP server it is reached by (the project's own: address and sign-in as in.Server says; its name is ServerNameFor) in one unit, with one history row.
func (s *Targets) Add(ctx context.Context, by int64, project string, in integrations.TargetSave) (integrations.Target, error) {
	in.Name = strings.TrimSpace(in.Name)
	if err := integrations.CheckTargetName(in.Name); err != nil {
		return integrations.Target{}, err
	}
	ts := in.Server
	ts.Name, ts.Transport, ts.Scope = ServerNameFor(project, in.Name), integrations.TransportHTTP, integrations.Scope{Project: project}
	ts, err := s.Servers.prepare(ctx, ts)
	if err != nil {
		return integrations.Target{}, err
	}
	var out integrations.Target
	err = s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		id, err := s.Servers.write(ctx, r, by, ts, true, false)
		if err != nil {
			return err
		}
		t, err := r.Targets().Add(ctx, project, in.Name, in.MayChange, id)
		if err != nil {
			return err
		}
		out = t
		return r.History().Record(ctx, targetEntry(by, "target.added", t, fmt.Sprintf("target %s of %s added: %s, %s", t.Name, project, t.Server.Address(), mayWords(t.MayChange)), ts.Scope))
	})
	return out, err
}

func mayWords(may bool) string {
	if may {
		return "agents may change it"
	}
	return "agents only read it"
}

func targetEntry(by int64, action string, t integrations.Target, summary string, sc integrations.Scope) integrations.HistoryEntry {
	return integrations.HistoryEntry{Actor: by, Kind: "config", Action: action, ProjectID: projectID(sc), Link: TargetsHref(t.Project), Summary: summary}
}

// Save edits the target: its name, whether agents may change it, its connector, and its server's address and sign-in (in.Server; the server's name and scope stay). The edit of the
// target and of the server is one unit.
func (s *Targets) Save(ctx context.Context, by int64, project, name string, in integrations.TargetSave) error {
	in.Name = strings.TrimSpace(in.Name)
	if err := integrations.CheckTargetName(in.Name); err != nil {
		return err
	}
	have, err := s.Get(ctx, project, name)
	if err != nil {
		return err
	}
	if have.Server.Transport == integrations.TransportStdio && !in.MayChange {
		return contract.Refuse(422, "Target %s is reached by a server started inside the run, which only the harness runs: Paranoia cannot hold it to read-only, so agents may change it. Use an HTTP MCP server for a target they may only read.", have.Name)
	}
	if in.MayChange != have.MayChange || in.Name != have.Name {
		live, err := s.UoW.Read().Targets().ProjectLiveRuns(ctx, project)
		if err != nil {
			return err
		}
		if len(live) > 0 {
			return contract.Refuse(409, "A run is going in project %s (%s): changing what agents may do on a target, or its name, waits until it has ended, so no run has its target changed under it.", project, live[0].Name)
		}
	}
	ts := have.Server
	ownServer := have.Server.Scope.Project == project
	sameSignIn := in.Server.Auth == have.Server.Auth || (in.Server.Auth.Kind == "" && have.Server.Auth.Kind == integrations.SignInNone)
	if !ownServer && (in.Server.URL != have.Server.URL || !sameSignIn) {
		return contract.Refuse(422, "The server %s of target %s is not this project's own, so its address and sign-in are changed on its Tool servers page (%s), not here.", have.Server.Name, have.Name, ToolServerHref(have.Server.Name))
	}
	if ownServer {
		ts.URL, ts.Auth = in.Server.URL, in.Server.Auth
	}
	ts, err = s.Servers.prepare(ctx, ts)
	if err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		if ownServer {
			if _, err := s.Servers.write(ctx, r, by, ts, false, false); err != nil {
				return err
			}
		}
		if err := r.Targets().Update(ctx, have.ID, in.Name, in.MayChange); err != nil {
			return err
		}
		return r.History().Record(ctx, targetEntry(by, "target.saved", have, fmt.Sprintf("target %s of %s saved: %s, %s", in.Name, project, ts.Address(), mayWords(in.MayChange)), ts.Scope))
	})
}

// Check is the owner's check of the target's server (ToolServers.Check): one tools/list with the credential a run of the project would present, recorded on the server.
func (s *Targets) Check(ctx context.Context, project, name string) (Checked, error) {
	t, err := s.Get(ctx, project, name)
	if err != nil {
		return Checked{}, err
	}
	return s.Servers.Check(ctx, t.Server.Name)
}

func (s *Targets) plan(project, name string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		t, err := r.Targets().Get(ctx, project, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		live, err := r.Targets().LiveRuns(ctx, project, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		key := integrations.TargetKey(project, t.Name)
		return integrations.Classify(integrations.ObjTarget, key, live), target{kind: integrations.ObjTarget, name: key, ids: []int64{t.ID}}, nil
	}
}

// Removal is what the Remove dialog shows for the target: the runs that are going with it (nothing else holds a target).
func (s *Targets) Removal(ctx context.Context, project, name string) (Plan, error) {
	return plan(ctx, s.UoW, s.plan(project, name))
}

// Remove takes the target away as a tombstone, and with it its MCP server when that is the project's own and nothing else uses it. It is refused while a run that is going has the
// target. One history row says what went.
func (s *Targets) Remove(ctx context.Context, by int64, project, name string) error {
	return remove(ctx, s.UoW, nil, by, nil, s.plan(project, name), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		t, err := r.Targets().Get(ctx, project, name)
		if err != nil {
			return err
		}
		if err := r.Targets().Drop(ctx, t.ID); err != nil {
			return err
		}
		words := "its tool server " + t.Server.Name + " is the project's own and nothing else uses it: removed too"
		srv, err := r.ToolServers().Get(ctx, t.Server.Name)
		switch {
		case err != nil:
			return err
		case srv.Scope.Project == project && len(srv.UsedBy) == 0:
			if err := r.ToolServers().Drop(ctx, srv.ID); err != nil {
				return err
			}
		default:
			words = "its tool server " + t.Server.Name + " stays"
		}
		return r.History().Record(ctx, targetEntry(by, "target.removed", t, fmt.Sprintf("target %s of %s removed (%s)", t.Name, project, words), srv.Scope))
	})
}
