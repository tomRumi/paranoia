package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
)

// ready answers GET /ready for the `ready` verb inside the container (design 8.1, 10.1): the provider has a secret set (the provider is not called), and tools/list on every granted server.
// Whether the secret is in the vault is the host check's (pkg/ready, secret_missing, by the vault's metadata, before this container starts); its value is read once, when it is handed to
// the run (Admin.runEnv). This check reads no secret (Fable review 2026-11-14 (b) 1: one read).
// The answer is a ready.Report; HTTP 200 whatever it says, so the harness reads the body.
func (lr *liveRun) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	rep := lr.checkReady(ctx)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(rep)
}

func (lr *liveRun) checkReady(ctx context.Context) ready.Report {
	rep := ready.Report{Ready: true, Problems: []ready.Problem{}}
	g := lr.grant
	// 1. the model provider
	p := g.Provider
	switch {
	case p.Auth == "none" || p.Auth == "":
		rep.Checked = append(rep.Checked, "provider "+p.Name+": no key to prove (auth none), not pinged")
	case p.Key == nil:
		rep.Add(ready.Problem{Code: "secret_missing", Class: ready.Configuration, Text: fmt.Sprintf("Provider %s has no secret set. Give it one in Settings, then Re-run.", p.Name)})
	default:
		rep.Checked = append(rep.Checked, "provider "+p.Name+": secret set (its value is read when the run starts)")
	}
	// 2. every granted MCP server answers, and has the tools the project requires
	for _, s := range g.Servers {
		if s.Access { // a session's server is connected to only after the owner's Allow, and a broken one does not stop the session
			continue
		}
		rep.Checked = append(rep.Checked, "mcp "+s.Name+": tools/list")
		gw := lr.gateway(s.Name)
		names, err := gw.listTools(ctx)
		if err != nil {
			cls := ready.Environment
			code := "mcp_down"
			text := fmt.Sprintf("MCP server %s does not answer (%v). It is asked again by itself.", s.Name, shorten(err))
			var rf contract.Refusal
			var fix *ready.Fix
			if errors.Is(err, errCredential) || gw.refused.Load() != 0 { // the credential is missing or the back end refused it: a person fixes it
				cls, code, text = ready.Configuration, "mcp_auth", fmt.Sprintf("MCP server %s refused the credential of this run (%v). Check the secret %s, then Re-run.", s.Name, shorten(err), credName(s))
			} else if errors.As(err, &rf) { // its address is on the never list: a person fixes it
				cls, code, text = ready.Configuration, "mcp_never_host", rf.Text+" Change its address on the tool server's page."
				fix = toolServerFix(s.Name)
			}
			rep.Add(ready.Problem{Code: code, Class: cls, Text: text, Fix: fix})
			continue
		}
		if g.Mode == "ro" || s.ReadOnly {
			switch none, err := lr.noReadTool(ctx, s); {
			case err != nil: // not knowing is not "ready": the run is asked again by itself
				rep.Add(ready.Problem{Code: "mcp_classes_unreadable", Class: ready.Environment, Text: fmt.Sprintf("The tool classes of MCP server %s cannot be read (%v). It is asked again by itself.", s.Name, shorten(err))})
			case none:
				rep.Add(ready.Problem{Code: "mcp_no_read_tool", Class: ready.Configuration, Text: fmt.Sprintf("The tool server %s has no tool classed read, so a read-only run could use none of it. Class its read tools on the tool server's page.", s.Name), Fix: toolServerFix(s.Name)})
			}
		}
		have := map[string]bool{}
		for _, n := range names {
			have[n] = true
		}
		for _, need := range s.RequireTools {
			if !have[need] {
				rep.Add(ready.Problem{Code: "mcp_missing_tool", Class: ready.Configuration, Text: fmt.Sprintf("MCP server %s does not offer the tool %q that this project requires.", s.Name, need)})
			}
		}
	}
	return rep
}

// noReadTool: is the server one of the run's targets (RunPlan.Targets) and none of its tools classed read? A run that is read-only on it could then call nothing of it, so the run is
// not started (the owner classes the tools on the server's form). Any other server is not asked.
func (lr *liveRun) noReadTool(ctx context.Context, s ServerGrant) (bool, error) {
	if !s.Target {
		return false, nil
	}
	var none bool
	err := lr.b.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM ao.mcp_tools t JOIN ao.mcp_servers m ON m.id=t.server_id WHERE m.name=$1 AND m.removed_at IS NULL AND t.class='read')`, s.Name).Scan(&none)
	return none, err
}

// toolServerFix is the link to the page of one tool server, where its address and its tool classes are set.
func toolServerFix(name string) *ready.Fix {
	return &ready.Fix{Href: "/integrations/tools/" + url.PathEscape(name), Label: "Open the tool server"}
}

func credName(s ServerGrant) string {
	if s.Cred == nil {
		return "(none set)"
	}
	return s.Cred.Name
}

func shorten(err error) string {
	m := err.Error()
	if len(m) > 160 {
		m = strings.ToValidUTF8(m[:160], "") + "... (cut; the rest is not kept)"
	}
	return m
}
