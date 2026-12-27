package broker

// An SSH server's list of allowed commands (PAR-222). It is read from the database at every call, so the owner's change counts for the next call of a run that is going, and it is
// held twice: in the gateway before a call is held for the owner or sent (refuseCommand), and in the SSH server itself before the vault, DNS and the connection (sshCall).

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/domain/integrations"
)

const sshListUnread = "the call was not made: the broker could not read the server's list of allowed commands, so nothing is run"

// sshList is the server's list as it is now; listed false = any command. A server that is not there, or cannot be read, is an error: nothing is run.
func (b *Broker) sshList(ctx context.Context, server string) (lines []string, listed bool, err error) {
	var address string
	if err := b.Pool.QueryRow(ctx, `SELECT coalesce(url,''), ssh_commands FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, server).Scan(&address, &lines); err != nil {
		return nil, false, err
	}
	return lines, address == integrations.BuiltinSSHListed || lines != nil, nil
}

// allowedCommand is the command to send for the one asked: as it is where any command is allowed, rebuilt where the server has a list. The error is what the agent is told.
func (b *Broker) allowedCommand(ctx context.Context, server, command string) (string, error) {
	lines, listed, err := b.sshList(ctx, server)
	if err != nil {
		b.logf("gateway %s: the list of allowed commands cannot be read: %v", server, err)
		return "", errors.New(sshListUnread)
	}
	if !listed {
		return command, nil
	}
	send, err := integrations.MatchCommand(lines, command)
	if err != nil {
		return "", errors.New("Refused: " + err.Error() + ". " + allowedWords(lines))
	}
	return send, nil
}

func allowedWords(lines []string) string {
	return "This server runs only these commands, one program and its arguments each, with no pipe, redirect or variable:\n- " + strings.Join(lines, "\n- ")
}

// describeRun adds the list, as it is at this tools/list, to the description of `run`.
func (b *Broker) describeRun(ctx context.Context, server string, res mcp.Result) mcp.Result {
	list, ok := res.(*mcp.ListToolsResult)
	if !ok {
		return res
	}
	lines, listed, err := b.sshList(ctx, server)
	if err == nil && !listed {
		return res
	}
	words := sshListUnread
	if err == nil {
		words = allowedWords(lines)
	}
	out := *list
	out.Tools = make([]*mcp.Tool, len(list.Tools))
	for i, t := range list.Tools {
		c := *t
		if c.Name == sshToolName {
			c.Description += "\n" + words
		}
		out.Tools[i] = &c
	}
	return &out
}

// refuseCommand is the gateway's check, before anything is held or recorded as sent. A refused command gets its row here: `refused`, with the command (secrets removed) and why.
func (g *gateway) refuseCommand(ctx context.Context, tool, class string, args json.RawMessage) (*mcp.CallToolResult, bool) {
	if !integrations.IsBuiltinSSH(g.sg.URL) || tool != sshToolName {
		return nil, false
	}
	var in struct{ Command string }
	if json.Unmarshal(args, &in) != nil || strings.TrimSpace(in.Command) == "" {
		return nil, false // the server says what a call needs
	}
	_, err := g.lr.b.allowedCommand(ctx, g.sg.Name, in.Command)
	if err == nil {
		return nil, false
	}
	var id int64
	if e := g.lr.b.Pool.QueryRow(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, args_redacted)
		SELECT id,$2::text,$3::text,$4::text,false,'refused',$5::jsonb FROM ao.runs WHERE id=$1 AND log_deleted_at IS NULL FOR SHARE RETURNING id`,
		g.lr.grant.RunID, g.sg.Name, tool, class, g.lr.redactedJSON(args)).Scan(&id); e != nil {
		g.lr.b.logf("run %s: cannot log a refused command: %v", g.lr.grant.RunKey, e)
	} else {
		g.lr.logDone(id, "refused", true, 0, nil, err.Error())
	}
	return toolError(err.Error()), true
}
