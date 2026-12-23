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
