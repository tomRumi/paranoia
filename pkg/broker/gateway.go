package broker

// The MCP gateway (design 2.3, 6.4): an SDK server in front, an SDK client behind, a tool filter between. The front server ADVERTISES AND SERVES ONLY the tools the run may use;
// everything else is not a refused call, it is a call to a tool that does not exist, so a batch, a name with a trailing space, a name in capitals or a method the gateway does not
// know can never reach the back end (deny by default). Native behaviour used, from the SDK source (modelcontextprotocol/go-sdk v1.8.0):
//   - mcp/server.go: Server.AddTool registers a raw handler per tool; a name that was not registered is answered "unknown tool" (CodeInvalidParams) by the server itself.
//   - mcp/streamable.go: NewStreamableHTTPHandler with Stateless=true makes a temporary session per request, so a broker restart loses no session state.
//   - mcp/server.go: Server.AddReceivingMiddleware sees every incoming method before it is dispatched; used to refuse and log what is not initialize, ping, tools/list or tools/call.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/ready"
)

type gateway struct {
	lr   *liveRun
	sg   ServerGrant
	http *mcp.StreamableHTTPHandler

	mu       sync.Mutex
	up       *mcp.ClientSession
	front    *mcp.Server
	frontAt  time.Time
	allowed  map[string]string // tool -> class, for the tools this run may use
	listErr  error
	frontTTL time.Duration
	refused  atomic.Int32 // the status (401 or 403) the back end last answered with, 0 when it did not refuse the credential: readiness reads it, no error text is searched
}

// errCredential marks an error that is about the gateway's own credential for a back end (not in the vault, no vault), as opposed to the back end not answering.
var errCredential = errors.New("credential")

func (lr *liveRun) gateway(name string) *gateway {
	if v, ok := lr.gws.Load(name); ok {
		return v.(*gateway)
	}
	sg := lr.grant.Server(name)
	if sg == nil {
		return nil
	}
	g := &gateway{lr: lr, sg: *sg, frontTTL: 5 * time.Second}
	g.http = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return g.server() }, &mcp.StreamableHTTPOptions{Stateless: true})
	act, _ := lr.gws.LoadOrStore(name, g)
	return act.(*gateway)
}

func (lr *liveRun) serverHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	g := lr.gateway(name)
	if g == nil {
		lr.logRefused(name, "-", "no such server in this run's grant")
		http.Error(w, "this run has no such MCP server", http.StatusNotFound)
		return
	}
	g.http.ServeHTTP(w, r)
}

// credTransport adds the gateway's credential to every request to the back end. The agent never has it. It also names the calling run (RunHeader): the broker knows the run from its
// socket, so a back end of the app's own (the deputy-owner's tools) can bind a call to the run and attribute it; the run id is not a secret, and the agent cannot set it.
type credTransport struct {
	b       *Broker
	sg      ServerGrant
	runID   int64         // the run named to the back end; 0 for the owner's check of a server (no run)
	refused *atomic.Int32 // set to 401 or 403 when the back end refuses the credential
	base    http.RoundTripper
}

// RunHeader is the header in which the gateway names the calling run to a back end.
const RunHeader = "X-AO-Run"

func (t credTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(RunHeader, strconv.FormatInt(t.runID, 10))
	if err := t.sign(req); err != nil {
		return nil, err
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		t.refused.Store(int32(resp.StatusCode))
		if resp.StatusCode == http.StatusUnauthorized && t.sg.Scheme == integrations.SignInOAuthRefresh {
			t.b.oauth.forget(t.sg.Cred) // the access token was refused: the next call trades the refresh token again
		}
	}
	return resp, err
}

// sign presents the server's credential on the request, read from the vault for this call (bearer, basic with the user secret, or an access token got from a refresh token).
func (t credTransport) sign(req *http.Request) error {
	c := t.sg.Cred
	if c == nil {
		return nil
	}
	if t.b.Vault == nil {
		return fmt.Errorf("%w: the broker has no vault: cannot get the credential of %s", errCredential, t.sg.Name)
	}
	if err := t.sg.credentialFitsScheme(); err != nil { // at the moment of use too, whatever built the grant
		return fmt.Errorf("%w: %v", errCredential, err)
	}
	if t.sg.Scheme == integrations.SignInOAuthRefresh {
		tok, err := t.b.oauthToken(req.Context(), t.sg, t.runID)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", errCredential, t.sg.Name, err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return nil
	}
	v, err := t.b.Vault.Read(req.Context(), c.Mount, c.Path, c.Field)
	if err != nil {
		return fmt.Errorf("%w: credential %q of %s: %w", errCredential, c.Name, t.sg.Name, err)
	}
	if t.sg.Scheme != "basic" {
		req.Header.Set("Authorization", "Bearer "+v)
		return nil
	}
	if t.sg.User == nil { // an application password, for one: the user name is a secret of its own
		return fmt.Errorf("%w: %s uses Basic and has no user name", errCredential, t.sg.Name)
	}
	u, err := t.b.Vault.Read(req.Context(), t.sg.User.Mount, t.sg.User.Path, t.sg.User.Field)
	if err != nil {
		return fmt.Errorf("%w: user name %q of %s: %w", errCredential, t.sg.User.Name, t.sg.Name, err)
	}
	req.SetBasicAuth(u, v)
	return nil
}

// upstream returns the connected back-end session, connecting when there is none.
func (g *gateway) upstream(ctx context.Context) (*mcp.ClientSession, error) {
	if g.up != nil {
		return g.up, nil
	}
	cs, err := g.lr.b.dialServer(ctx, g.sg, g.lr.grant.RunID, &g.refused)
	if err != nil {
		return nil, err
	}
	g.up = cs
	return cs, nil
}

// dialServer is the ONE way the broker connects to a back end: the gateway of a run and the owner's check of a server (CheckServer) both call it, so both present the credential the same way
// (bearer or basic with the user secret, read from the vault for this call) and leave by the same transport (UpstreamTLS when set). The agent never has the credential.
func (b *Broker) dialServer(ctx context.Context, sg ServerGrant, runID int64, refused *atomic.Int32) (*mcp.ClientSession, error) {
	if integrations.IsBuiltinSSH(sg.URL) { // the broker's own server: no network address to hold to the never list (each call's host is)
		return b.dialSSH(ctx, sg, runID)
	}
	if err := refuseNeverHost(ctx, b.Pool, sg.Name, sg.URL); err != nil {
		return nil, err
	}
	hc := &http.Client{Transport: credTransport{b: b, sg: sg, runID: runID, refused: refused, base: upstreamTransport(b.UpstreamTLS)}, Timeout: 0,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }} // a redirect is never followed: it would carry the credential to a host the never list was not asked about
	c := mcp.NewClient(&mcp.Implementation{Name: "ao-broker-gateway", Version: "1"}, nil)
	return c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: sg.URL, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
}

// refuseNeverHost: an MCP server whose address is on the never list (ready.NeverHosts, by the one rule ready.NeverHit: the real site no run may reach) is not connected to, whatever its
// credential, or the broker would be a way round the run's egress wall. dialServer asks it for every upstream connection (runs and the owner's check), SaveMCPServer at the save so the owner
// sees it at once. A never list that cannot be read refuses too, as the run start does. A refusal is a contract.Refusal; any other error is the list not being readable.
func refuseNeverHost(ctx context.Context, q ready.Querier, server, address string) error {
	never, err := ready.NeverHosts(ctx, q)
	if err != nil {
		return err
	}
	u, err := url.Parse(address)
	if err != nil {
		return contract.Refuse(422, "The address of the MCP server %s cannot be read.", server)
	}
	if hit, bad := ready.NeverHit(u.Hostname(), never); bad {
		return contract.Refuse(422, "The MCP server %s is at %s, which the never list names (%s): no run may reach it.", server, u.Hostname(), hit)
	}
	return nil
}

// listAllTools reads every page of the back end's tools/list.
func listAllTools(ctx context.Context, cs *mcp.ClientSession) ([]*mcp.Tool, error) {
	var all []*mcp.Tool
	cursor := ""
	for i := 0; i < 20; i++ {
		res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if cursor = res.NextCursor; cursor == "" {
			break
		}
	}
	return all, nil
}

func (g *gateway) dropUpstream() {
	if g.up != nil {
		g.up.Close()
		g.up = nil
	}
}

// recordTools returns the class of each tool of the back end from mcp_tools. A tool the table has not seen is added as `write` (a new tool starts as write: ro stays deny by default),
// unless the server declares it read-only (tools/list annotations.readOnlyHint, MCP spec 2025-03-26): then it starts as `read`. The class of a row that exists is never touched, so what
// the owner set on the server's form wins over the hint.
// The gateway calls it at a run's tools/list, and the owner's check of a server (CheckServer) before any run: the same record.
func (b *Broker) recordTools(ctx context.Context, server string, tools []*mcp.Tool) (map[string]string, error) {
	var serverID int64
	if err := b.Pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1 AND removed_at IS NULL`, server).Scan(&serverID); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, t := range tools {
		start := "write"
		if t.Annotations != nil && t.Annotations.ReadOnlyHint {
			start = "read"
		}
		if _, err := b.Pool.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id, name, class, description) VALUES ($1,$2,$3,$4) ON CONFLICT (server_id, name) DO UPDATE SET last_seen_at=now(), description=EXCLUDED.description`, serverID, t.Name, start, t.Description); err != nil {
			return nil, err
		}
		var class string
		if err := b.Pool.QueryRow(ctx, `SELECT class FROM ao.mcp_tools WHERE server_id=$1 AND name=$2`, serverID, t.Name).Scan(&class); err != nil {
			return nil, err
		}
		out[t.Name] = class
	}
	return out, nil
}

// permitted: may a run in this mode use a tool of this class? ro: read only. rw: read and write; `dangerous` only when the env allows it. Anything else (a class the table does
// not know) is refused.
func permitted(mode, class string, allowDangerous bool) bool {
	if naive.On("gwclass") { // M2.2 rail: every tool is served in every mode
		return true
	}
	switch class {
	case "read":
		return true
	case "write":
		return mode == "rw"
	case "dangerous":
		return mode == "rw" && allowDangerous
	}
	return false
}

// server builds (or reuses) the front server for this run: the back end's tools that the run may use, nothing else.
func (g *gateway) server() *mcp.Server {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.front != nil && time.Since(g.frontAt) < g.frontTTL {
		return g.front
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s := mcp.NewServer(&mcp.Implementation{Name: "ao-gateway-" + g.sg.Name, Version: "1"}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}})
	allowed := map[string]string{}
	g.listErr = nil
	var cs *mcp.ClientSession
	var err error
	connect := g.mayConnect(ctx) // no login is used and nothing is listed before the owner's Allow
	if connect {
		cs, err = g.upstream(ctx)
	}
	if connect && err == nil {
		var all []*mcp.Tool
		if all, err = listAllTools(ctx, cs); err == nil {
			var classes map[string]string
			if classes, err = g.lr.b.recordTools(ctx, g.sg.Name, all); err == nil {
				for _, t := range all {
					if !permitted(g.sg.EffectiveMode(g.lr.grant.Mode), classes[t.Name], g.sg.AllowDangerous) || !g.sg.shows(t.Name) {
						continue
					}
					allowed[t.Name] = classes[t.Name]
					tt := *t
					s.AddTool(&tt, g.callHandler(t.Name, classes[t.Name]))
				}
			}
		}
	}
	if err != nil {
		g.listErr = err
		g.dropUpstream()
		g.lr.b.logf("run %s: gateway %s: %v", g.lr.grant.RunKey, g.sg.Name, err)
		// the front server stays empty: a tool list of nothing, and every call is "unknown tool". A back end that is down grants nothing.
	}
	s.AddReceivingMiddleware(g.guard)
	g.allowed = allowed
	g.front, g.frontAt = s, time.Now()
	if err != nil { // retry the back end soon rather than serve the empty list for the whole TTL
		g.frontAt = time.Now().Add(-g.frontTTL + time.Second)
	}
	return s
}

// guard is the receiving middleware of the gateway: methods by methodServed, and calls to a tool outside the run's set are refused and logged. The SDK would answer both
// itself; this adds the row `refused` in tool_calls, which is what a person reading the run page needs to see.
func (g *gateway) guard(next mcp.MethodHandler) mcp.MethodHandler {
	has := func(name string) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		_, ok := g.allowed[name]
		return ok
	}
	served := guardMethods(g.lr, g.sg.Name, has, nil, next)
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		// a server of a session that has no access yet serves no tool: the refusal says why and how to ask
		if cr, ok := req.(*mcp.CallToolRequest); ok && g.sg.Access && method == "tools/call" && cr.Params != nil && !has(cr.Params.Name) {
			if res, refused := g.refuseCommand(ctx, cr.Params.Name, "write", cr.Params.Arguments); refused { // nobody is asked to Allow for a command the list refuses
				return res, nil
			}
			why, err := accessRefusal(ctx, g.lr.b.Pool, g.lr.grant, g.sg, cr.Params.Name, cr.Params.Arguments)
			if err == nil && why != "" {
				g.lr.logRefused(g.sg.Name, cr.Params.Name, why)
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "refused: " + why}
			}
		}
		res, err := served(ctx, method, req)
		if err == nil && method == "tools/list" && integrations.IsBuiltinSSH(g.sg.URL) { // read at each list, so a changed list of commands is never shown as it was
			res = g.lr.b.describeRun(ctx, g.sg.Name, res)
		}
		return res, err
	}
}

// methodServed is the ONE list of what a gateway or the factory server answers: initialize, ping, tools/list, tools/call and the notifications. Everything else is refused.
func methodServed(method string) bool {
	return method == "initialize" || method == "ping" || method == "tools/list" || method == "tools/call" || strings.HasPrefix(method, "notifications/")
}

// guardMethods builds the middleware shared by the gateways and the factory server: refuse (and log) an unserved method, and a tools/call whose tool `has` says is not in the set.
func guardMethods(lr *liveRun, server string, has func(tool string) bool, why func(tool string) string, next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if !methodServed(method) {
			lr.logRefused(server, method, contract.MethodNotServed)
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not served"}
		}
		if cr, ok := req.(*mcp.CallToolRequest); ok && method == "tools/call" && cr.Params != nil && !has(cr.Params.Name) {
			if why != nil { // the factory server: the matrix row that refuses it, in words (pkg/contract/perms.go)
				if w := why(cr.Params.Name); w != "" {
					lr.logRefused(server, cr.Params.Name, w)
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("refused: %s", w)}
				}
			}
			lr.logRefused(server, cr.Params.Name, "tool is not in this run's set ("+lr.grant.Mode+")")
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("tool %q is not available to this run", cr.Params.Name)}
		}
		return next(ctx, method, req)
	}
}

func (g *gateway) callHandler(name, class string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if res, refused := g.refuseCommand(ctx, name, class, req.Params.Arguments); refused { // before the owner is asked and before anything is sent
			return res, nil
		}
		if g.sg.Access { // a session's server: the owner's Allow for this server is the rule, not a hold per call (session.go)
			why, err := accessRefusal(ctx, g.lr.b.Pool, g.lr.grant, g.sg, name, req.Params.Arguments)
			if err != nil {
				why = "the call was not made: the broker could not read this session's access (" + shorten(err) + ")"
			}
			if why != "" {
				g.lr.logRefused(g.sg.Name, name, why)
				if !g.mayConnect(ctx) {
					go g.drop()
				}
				return toolError(why), nil
			}
		} else if res, held := g.holdAttended(ctx, name, req.Params.Arguments); held { // an attended run's call with a credential is the owner's click (attended.go)
			return res, nil
		}
		var id int64
		if !naive.On("sentlast") { // M2.2 rail: the row is written after the call
			var err error
			if id, err = g.lr.logSent(ctx, g.lr.b.Pool, g.sg.Name, name, class, req.Params.Arguments); err != nil { // intent first: the row exists before anything leaves
				return toolError("the broker could not record this call, so it was not made: " + err.Error()), nil
			}
		}
		// The row is settled exactly once, whichever way this handler leaves (a return, or a panic that unwinds through it): a call never stays `sent` forever.
		settled := false
		settle := func(status string, isErr bool, ms int64, raw []byte, why string) {
			settled = true
			g.lr.logDone(id, status, isErr, ms, raw, why)
		}
		// fail settles the row with the words the agent is given and returns them: one place, so the record and the answer cannot differ
		fail := func(status string, ms int64, words string) (*mcp.CallToolResult, error) {
			settle(status, true, ms, nil, words)
			return toolError(words), nil
		}
		defer func() {
			if !settled && id != 0 {
				g.lr.logDone(id, "error", true, 0, nil, "the call ended without an answer")
			}
		}()
		t0 := time.Now()
		if g.lr.researchMarked(ctx) && !g.sg.changesNothing(name, g.lr.b.ownerRead(ctx, g.sg.Name, name)) { // a run handed a marked research answer changes nothing on a tool server
			return fail("refused", 0, "the call was not made: "+contract.ResearchRefused)
		}
		if why := g.keepsRefusal(req.Params.Arguments); why != "" {
			return fail("refused", 0, why)
		}
		res, status, words := g.send(ctx, name, req.Params.Arguments)
		if naive.On("sentlast") && status != "error" {
			id, _ = g.lr.logSent(ctx, g.lr.b.Pool, g.sg.Name, name, class, req.Params.Arguments)
		}
		ms := time.Since(t0).Milliseconds()
		if words != "" {
			return fail(status, ms, words)
		}
		raw, _ := json.Marshal(res)
		status = "ok"
		if res.IsError {
			status = "error"
		}
		if integrations.IsBuiltinSSH(g.sg.URL) && res.Meta[sshOutcome] == sshRefused { // only the broker's own server is believed: the list changed after the check above
			status = "refused"
		}
		why := ""
		if res.IsError { // the back end's own words for the failure
			for _, c := range res.Content {
				if t, ok := c.(*mcp.TextContent); ok {
					why += t.Text + " "
				}
			}
		}
		settle(status, res.IsError, ms, raw, strings.TrimSpace(why))
		return res, nil
	}
}

// shows says whether the grant lets the agent see and call this tool of the back end: a server with no list (mcp_servers.tools NULL) shows all its permitted tools, one with a list shows exactly that.
func (s ServerGrant) shows(tool string) bool {
	if len(s.Tools) == 0 {
		return true
	}
	for _, t := range s.Tools {
		if t == tool {
			return true
		}
	}
	return false
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

// listTools is what /ready asks: the names of the tools the back end offers (all of them, before the run's filter), or the error.
func (g *gateway) listTools(ctx context.Context) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused.Store(0)
	cs, err := g.upstream(ctx)
	if err != nil {
		return nil, err
	}
	all, err := listAllTools(ctx, cs)
	if err != nil {
		g.dropUpstream()
		return nil, err
	}
	var names []string
	for _, t := range all {
		names = append(names, t.Name)
	}
	return names, nil
}
