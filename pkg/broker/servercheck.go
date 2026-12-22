package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// ServerCheck is the answer of the owner's check of an MCP server: the tool names it offered (each now in ao.mcp_tools, a new one classed write, as the gateway records them at a run's
// tools/list), or, in words, why they could not be had. The save of the server does not depend on it.
type ServerCheck struct {
	Tools   []string `json:"tools"`
	Problem string   `json:"problem,omitempty"` // the raw text of what failed, for the "Details" of the owner's page
	Class   string   `json:"class,omitempty"`   // what went wrong in the owner's terms (pkg/domain/integrations ownerwords.go classes)
}

// CheckServer makes ONE tools/list call to the server with the credential a run of the project would present (dialServer, as the gateway) and records the names it offers (recordTools, as the
// gateway). It is how the names exist before the first run: the owner can class them on the server's form at once. The vault and the server's address are the broker's, so the app asks for it
// over the admin socket (AdminClient.CheckServer). An unknown server is an error; a server that cannot be reached or refuses the credential is a Problem with its Class.
func (b *Broker) CheckServer(ctx context.Context, server, project string) (ServerCheck, error) {
	var id int64
	if err := b.Pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1 AND transport='http' AND removed_at IS NULL`, strings.TrimSpace(server)).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
		return ServerCheck{}, errNoServer
	} else if err != nil {
		return ServerCheck{}, err
	}
	sg, ok, err := serverGrant(ctx, b.Pool, id, false, "rw", project, "")
	if err != nil {
		return ServerCheck{Class: string(integrations.ClassNoCredential), Problem: fmt.Sprintf("The credential of %s cannot be used for %s (%s).", server, project, shorten(err))}, nil
	}
	if !ok {
		return ServerCheck{Class: string(integrations.ClassPlain), Problem: server + " has a credential per project and agent: its tools are seen at a run."}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var refused atomic.Int32
	fail := func(err error) (ServerCheck, error) {
		var rf contract.Refusal
		if errors.As(err, &rf) { // its address is on the never list
			return ServerCheck{Class: string(integrations.ClassBlocked), Problem: rf.Text}, nil
		}
		if errors.Is(err, errCredential) || refused.Load() != 0 {
			return ServerCheck{Class: string(integrations.ClassAuth), Problem: fmt.Sprintf("%s refused the credential (%s). Check the secret %s.", server, shorten(err), credName(sg))}, nil
		}
		return ServerCheck{Class: string(integrations.ClassUnreachable), Problem: fmt.Sprintf("%s does not answer (%s).", server, shorten(err))}, nil
	}
	cs, err := b.dialServer(ctx, sg, 0, &refused)
	if err != nil {
		return fail(err)
	}
	defer cs.Close()
	tools, err := listAllTools(ctx, cs)
	if err != nil {
		return fail(err)
	}
	if _, err := b.recordTools(ctx, sg.Name, tools); err != nil {
		return ServerCheck{}, err
	}
	out := ServerCheck{Tools: []string{}}
	for _, t := range tools {
		out.Tools = append(out.Tools, t.Name)
	}
	return out, nil
}

var errNoServer = errors.New("there is no such HTTP MCP server")

func (a *Admin) checkServer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Project string `json:"project"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
	res, err := a.B.CheckServer(r.Context(), r.PathValue("server"), in.Project)
	if errors.Is(err, errNoServer) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, shorten(err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(res)
}
