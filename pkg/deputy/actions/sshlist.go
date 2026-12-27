package actions

import (
	"context"
	"errors"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// An SSH server's list of allowed commands is the signed-in owner's alone (PAR-222). The deputy-owner may save a listed server's other fields, but may not set, change or clear a
// list, remove a listed server, change its address or credential, or give another SSH server the credential of a listed one, which would be the same login with any command.

func listedRefusal(name string) error {
	return contract.Refuse(403, "The list of allowed commands of the SSH server %s is the owner's alone to change, with its address and credential: the owner does that on the server's page (%s). A save that leaves them as they are goes through.", name, svc.ToolServerHref(name))
}

func holdListOnSave(ctx context.Context, api ToolServersAPI, in integrations.ToolServer) error {
	all, err := api.List(ctx)
	if err != nil {
		return err
	}
	var have integrations.ToolServer
	listed := map[string]string{} // credential -> a listed server that signs in with it
	for _, x := range all {
		if x.Name == strings.TrimSpace(in.Name) {
			have = x
		}
		if len(x.Commands) > 0 {
			listed[x.Auth.Cred] = x.Name
		}
	}
	if in.Commands != nil && !slices.Equal(in.Commands, have.Commands) {
		return listedRefusal(strings.TrimSpace(in.Name))
	}
	ssh := integrations.IsBuiltinSSH(strings.TrimSpace(in.URL))
	if len(have.Commands) > 0 {
		if !ssh || in.Transport != have.Transport || in.Auth.Kind != have.Auth.Kind || in.Auth.Cred != have.Auth.Cred {
			return listedRefusal(have.Name)
		}
		return nil
	}
	if other := listed[in.Auth.Cred]; other != "" && ssh && (!have.Builtin() || have.Auth.Cred != in.Auth.Cred) {
		return listedRefusal(other)
	}
	return nil
}

func holdListOnRemove(ctx context.Context, api ToolServersAPI, name string) error {
	x, err := api.Get(ctx, name)
	var no contract.Refusal
	if errors.As(err, &no) && no.Code == 404 {
		return nil // Remove says it itself
	}
	if err != nil {
		return err
	}
	if len(x.Commands) > 0 {
		return listedRefusal(x.Name)
	}
	return nil
}
