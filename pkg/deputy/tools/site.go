package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

const limitsPage = "[Limits](/settings/limits)"

// siteStatus says how a host is connected (PAR-110): names, states and the pages to open, never a secret, an address's path or a login. It changes nothing.
func (s *Server) siteStatus(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	var in struct{ Host string }
	if err := decode(args, &in); err != nil {
		return "", err
	}
	host := hostOf(in.Host)
	if !environment.HostSyntax(host) {
		return "", errors.New("give a host name or address, for example shop.example.com")
	}
	never, err := ready.NeverHosts(ctx, s.DB)
	if err != nil {
		return "", err
	}
	if rule, hit := environment.NeverHit(host, never); hit {
		return fmt.Sprintf("%s is on the never list (%s): no run may reach it and access to it cannot be requested. The owner changes the list under %s", host, rule, limitsPage), nil
	}
	var project string // the project the calling session is about; "" for none
	if err := s.DB.QueryRow(ctx, `SELECT coalesce((SELECT p.slug FROM ao.runs r JOIN ao.projects p ON p.id=r.project_id WHERE r.id=$1 AND p.kind<>'system'), '')`, by.RunID).Scan(&project); err != nil {
		return "", err
	}
	servers, err := store.UnitOfWork{DB: s.DB}.Read().ToolServers().List(ctx)
	if err != nil {
		return "", err
	}
	var out []string
	var ssh []string
	for _, sv := range servers {
		page := "[" + sv.Name + "](/integrations/tools/" + sv.Name + ")"
		if sv.URL == integrations.BuiltinSSH {
			ssh = append(ssh, page)
			continue
		}
		if !environment.SameHost(hostOf(sv.URL), host) {
			continue
		}
		var projects []string
		if sv.Scope.Project != "" {
			projects = append(projects, sv.Scope.Project)
		}
		for _, u := range sv.UsedBy {
			if u.ProjectRuns() && u.Project != "" && !slices.Contains(projects, u.Project) {
				projects = append(projects, u.Project)
			}
		}
		line := "tool server " + page
		switch {
		case project != "" && slices.Contains(projects, project):
			line = "connected to this session's project " + project + ": " + line + ". Ask with request_access; see the " + targetsPage(project)
		case len(projects) > 0:
			var pages []string
			for _, p := range projects {
				pages = append(pages, targetsPage(p))
			}
			word := "connected to another project"
			if project == "" {
				word = "connected to a project; a new session about that project can ask for it"
			}
			line = word + ": " + line + "; see the " + strings.Join(pages, ", ")
		default:
			line = "saved, but no project uses it: " + line
		}
		if !sv.LastCheck.At.IsZero() && !sv.LastCheck.OK {
			line += fmt.Sprintf(". Failing check (%s): %s", sv.LastCheck.Class, clip(sv.LastCheck.Text, 300))
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		where := "[Add a tool server](/integrations/tools/new)"
		if project != "" {
			where = "the " + targetsPage(project)
		}
		out = append(out, fmt.Sprintf("%s is not connected: no tool server has this address. The owner connects it under %s; logins are kept under [Credentials](/integrations/credentials)", host, where))
		if len(ssh) > 0 {
			out = append(out, "SSH servers record no host, so one of these may reach it over SSH: "+strings.Join(ssh, ", "))
		}
	}
	out = append(out, "Copy these Markdown links into the answer as they are, so the owner can click them.")
	return string(s.scrub([]byte(strings.Join(out, "\n")))), nil
}

func targetsPage(project string) string {
	return "[targets of " + project + "](/projects/" + project + "/targets)"
}

// hostOf is the host name of a URL, a host:port or a bare host.
func hostOf(v string) string {
	v = strings.TrimSpace(v)
	if !strings.Contains(v, "://") {
		v = "//" + v
	}
	u, err := url.Parse(v)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}
