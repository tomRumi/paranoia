package integrations

// The SSH server's list of allowed commands on the tool server form: "Any command" or "Only these commands".

import (
	"context"
	"net/url"

	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
)

const (
	commandsAny  = "any"
	commandsOnly = "only"
)

var errAskAny = contract.Refuse(409, "The run tool is classed read, so with \"Any command\" a read-only run could run any command on the hosts. Tick the confirmation below to save that, or class run as write.")

// saveServer saves what the form says. A form that names the choice of commands is the owner's word about the list; one that does not keeps the list as it is.
func (s *S) saveServer(ctx context.Context, user int64, ts domain.ToolServer, f *formVM, post url.Values) error {
	mode := post.Get("commands_mode")
	if post.Get("transport") != kindSSH || (mode != commandsAny && mode != commandsOnly) {
		return s.ToolServers.Save(ctx, user, ts, f.New)
	}
	if mode == commandsOnly {
		ts.Commands = domain.CommandLines(f.Commands)
		if err := domain.CheckCommandList(ts.Commands); err != nil {
			return err
		}
	} else if !f.New && post.Get("confirm_any") != "on" { // held here, not by a script: a post without the yes changes nothing
		have, err := s.ToolServers.Get(ctx, ts.Name)
		if err != nil {
			return err
		}
		class := ts.Classes["run"]
		if class == "" {
			class = have.Classes["run"]
		}
		if len(have.Commands) > 0 && class == "read" {
			f.AskAny = true
			return errAskAny
		}
	}
	return s.ToolServers.SaveWithCommands(ctx, user, ts, f.New)
}
