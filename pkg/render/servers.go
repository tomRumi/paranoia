package render

import (
	"context"
	"fmt"
	"strings"
)

// serversText lists each MCP server of the run with the tools it may call.
func (r *Renderer) serversText(ctx context.Context, x *run, servers []string, mounts map[string]mount) (string, error) {
	var b strings.Builder
	for _, s := range servers {
		if m, ok := mounts[s]; ok { // a memory mount: exactly the tools its grant lists, and its one line
			fmt.Fprintf(&b, "MCP server %s (each tool is called as mcp__%s__ followed by its name): %s\n  %s\n", s, s, strings.Join(m.tools, ", "), m.note)
			continue
		}
		rows, err := r.Pool.Query(ctx, `SELECT t.name, t.class FROM ao.mcp_tools t JOIN ao.mcp_servers m ON m.id=t.server_id WHERE m.name=$1 AND m.removed_at IS NULL ORDER BY t.name`, s)
		if err != nil {
			return "", err
		}
		var tools []string
		for rows.Next() {
			var n, c string
			rows.Scan(&n, &c)
			if x.Mode == "rw" || c == "read" {
				tools = append(tools, n+" ("+c+")")
			}
		}
		rows.Close()
		fmt.Fprintf(&b, "MCP server %s (each tool is called as mcp__%s__ followed by its name): %s\n", s, s, orNone(strings.Join(tools, ", ")))
	}
	if len(servers) > 0 {
		b.WriteString("\n")
	}
	return b.String(), nil
}

// sessionText is what a turn of a session about a project is told of that project's servers: each one's state now, and how to ask (pkg/broker session.go holds the rule). "" for any other run.
func (r *Renderer) sessionText(ctx context.Context, x *run) (string, error) {
	g, _, _, _ := grantOf(x.GrantRaw)
	if g.SessionChat == 0 {
		return "", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "This session is about the project %s: you work in its environment, by its goals and instructions, with its memory; your own tools stay yours, and there is no open web. None of the project's servers is reached without the owner's Allow, one server (for SSH one user and host) at a time, for this session only:\n", x.Slug)
	n := 0
	for _, sv := range g.Servers {
		if !sv.Access {
			continue
		}
		n++
		rows, err := r.Pool.Query(ctx, `SELECT DISTINCT ON (a.ssh_user, a.ssh_host) a.state, a.ssh_user, a.ssh_host FROM ao.session_access a JOIN ao.mcp_servers m ON m.id=a.server_id
			WHERE a.chat_id=$1 AND m.name=$2 AND m.removed_at IS NULL ORDER BY a.ssh_user, a.ssh_host, a.id DESC`, g.SessionChat, sv.Name)
		if err != nil {
			return "", err
		}
		var states []string
		for rows.Next() {
			var state, user, host string
			if err := rows.Scan(&state, &user, &host); err != nil {
				rows.Close()
				return "", err
			}
			if host != "" {
				host = " for " + user + " on " + host
			}
			states = append(states, strings.ReplaceAll(state, "_", " ")+host)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
		if len(states) == 0 {
			states = []string{"not asked"}
		}
		kind := ""
		if sv.Target {
			kind = " (a target: calls may change it)"
			if sv.ReadOnly || x.Mode == "ro" {
				kind = " (a target, read only: only tools that read)"
			}
		}
		fmt.Fprintf(&b, "- %s%s: %s\n", sv.Name, kind, strings.Join(states, ", "))
	}
	if n == 0 {
		b.WriteString("- the project has none\n")
	}
	for _, w := range g.LeftOut {
		fmt.Fprintf(&b, "Left out until the owner repairs it on its page (/integrations/tools): %s\n", w)
	}
	b.WriteString("To use one, call mcp__factory__request_access with server and reason (SSH also ssh_user and ssh_host), say what you asked for and end your answer; after Allow you are started again. Never ask for a password, key or token in a message, and never repeat a secret value you meet.\n\n")
	return b.String(), nil
}
