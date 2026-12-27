package broker

// Attended runs (migration 0744): a chat turn a person typed has open egress, so what it could do with a stored credential is the owner's click, not the agent's call. The gateway holds
// every call such a run makes to a tool server that carries a credential as a proposal row (ao.proposals, source toolserver); on Do it the app claims the row and asks the broker over the
// admin socket to run it (RunProposal), so the credential is used on the host, by the broker, and never enters the container.
// A research-marked run (slice 10C: the turn has received a research answer) is held the same way for a server that carries a credential, unless the owner allowed that after research.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
)

// deputyToolsServer is the deputy-owner's own tool server: its writes are held by its own code (pkg/deputy/tools Call), by the tool's class, so the gateway does not hold its reads.
const deputyToolsServer = "deputy_tools"

// holdsAttended says whether a call to this server by an attended run is held. The deputy-owner's own tools are not (they hold by tool class, in their own code). A server that carries a
// credential is held for every tool, a read too: the credential would be used on the host for what the run read on the web. Any other server (a memory mount, a browser, a server with no
// credential) is held for every call that changes something (changesNothing).
func (s ServerGrant) holdsAttended(tool string, ownerRead bool) bool {
	if s.Name == deputyToolsServer {
		return false
	}
	if s.Cred != nil && !s.Keeps {
		return true
	}
	return !s.changesNothing(tool, ownerRead)
}

// holdsAfterResearch says whether a call to this server by a research-marked run (slice 10C) is held: a server that carries a credential, for every tool, except a server that keeps what
// it is sent (a memory mount), whose owner-classed reads are served. A server with no credential is not held: the hold is about using a login on the run's behalf.
func (s ServerGrant) holdsAfterResearch(tool string, ownerRead bool) bool {
	if s.Name == deputyToolsServer || s.Cred == nil {
		return false
	}
	return !s.Keeps || !s.changesNothing(tool, ownerRead)
}

// changesNothing says whether a call leaves the server as it was, ownerRead being that the OWNER classed the tool read (a back end's own readOnlyHint, which seeds a class on first
// sight, never decides that). The class alone does not say it of a server that keeps what it is sent: a memory mount's learn and retire are classed read so that a read-only run may
// learn, so of such a server only recall changes nothing.
func (s ServerGrant) changesNothing(tool string, ownerRead bool) bool {
	return ownerRead && (!s.Keeps || tool == "recall")
}

// memoryNote says whether a held call is a memory note, which clef and a separate run of the deputy-owner decide (pkg/deputy/notes), not the owner: learn and retire of Paranoia's
// own memory mounts.
func (s ServerGrant) memoryNote(tool string) bool {
	return s.Keeps && (s.Name == "project_memory" || s.Name == "agent_memory") && (tool == "learn" || tool == "retire")
}

// hasOpenEgress says whether a person typed the turn of a run with open web on: open_egress, or writes_held, a session about a project that gets no open web but holds its writes all the same.
func (lr *liveRun) hasOpenEgress(ctx context.Context) (bool, error) {
	var open bool
	err := lr.b.Pool.QueryRow(ctx, `SELECT open_egress OR writes_held FROM ao.runs WHERE id=$1`, lr.grant.RunID).Scan(&open)
	return open, err
}

// holdRule is why a call is held, "" for not held. Open egress first, and the switch after research never applies to it; a research-marked run (runs.research_marked, read at every call
// because a turn is marked the moment a research answer reaches it) is held by holdsAfterResearch unless the owner turned on deputy_after_research_toolservers.
func (g *gateway) holdRule(ctx context.Context, tool string) (string, error) {
	var open, marked bool
	if err := g.lr.b.Pool.QueryRow(ctx, `SELECT open_egress OR writes_held, research_marked FROM ao.runs WHERE id=$1`, g.lr.grant.RunID).Scan(&open, &marked); err != nil {
		return "", err
	}
	if open {
		if g.sg.holdsAttended(tool, g.lr.b.ownerRead(ctx, g.sg.Name, tool)) {
			return "held for the owner's confirmation (attended run)", nil
		}
		return "", nil
	}
	if !marked || !g.sg.holdsAfterResearch(tool, g.lr.b.ownerRead(ctx, g.sg.Name, tool)) {
		return "", nil
	}
	if g.sg.memoryNote(tool) { // the switch for tool servers is not about memory: a note is screened and decided whatever it says
		return "set aside (research-marked turn)", nil
	}
	allowed, err := config.Get(ctx, store.SettingsUnit{DB: g.lr.b.Pool}.Read().Settings(), config.ToolServersAfterResearch.Key)
	if err != nil || !allowed { // a switch that cannot be read holds
		return "held for the owner's confirmation (research-marked turn)", nil
	}
	return "", nil
}

// ownerRead says whether the OWNER classed the tool read (mcp_tools.owner_class: set by the Tool servers page, the seed, an import; never by the broker's first sight of a back end's hint).
func (b *Broker) ownerRead(ctx context.Context, server, tool string) bool {
	var ok bool
	err := b.Pool.QueryRow(ctx, `SELECT t.class='read' AND t.owner_class FROM ao.mcp_tools t JOIN ao.mcp_servers m ON m.id=t.server_id WHERE m.name=$1 AND m.removed_at IS NULL AND t.name=$2`, server, tool).Scan(&ok)
	return err == nil && ok
}

// holdAttended stores the call as a proposal when the run's hold rule (holdRule: open egress, or a research-marked turn) holds it. held is true when the call must not go on; res is then what the agent is told.
// The held call has its own row in tool_calls (refused, with the reason), so the run page shows it, and so has a call that could not be held.
func (g *gateway) holdAttended(ctx context.Context, tool string, args json.RawMessage) (res *mcp.CallToolResult, held bool) {
	if g.sg.Name == deputyToolsServer {
		return nil, false
	}
	refuse := func(why string) (*mcp.CallToolResult, bool) {
		g.lr.logRefused(g.sg.Name, tool, why)
		return toolError(why), true
	}
	why, err := g.holdRule(ctx, tool)
	if err != nil {
		return refuse("the call was not made: the broker could not tell whether this run's calls are held (" + shorten(err) + ")")
	}
	if why == "" {
		return nil, false
	}
	// compacted, never marshalled again: the size is the one the agent sent (Marshal turns <, > and & into six bytes each)
	var sent bytes.Buffer
	raw := []byte("{}")
	if json.Compact(&sent, args) == nil && sent.String() != "null" {
		raw = sent.Bytes()
	}
	note := g.sg.memoryNote(tool)
	if note && json.Unmarshal(raw, new(map[string]any)) != nil { // whoever decides it could neither read it nor write it
		return refuse("the call was not made: its arguments are no JSON object")
	}
	if no := g.holdRefusal(raw); no != "" {
		return refuse(no)
	}
	kind, status := "", "pending"
	said := "proposed; waiting for the owner. Nothing was done. The owner sees it in the thread with Do it and Drop; the result will be in the thread when they decide."
	if note {
		kind, status, why = "note", "queued", "set aside for screening and the deputy-owner's decision: this run has read the open web or research"
		said = "set aside; not in memory. This run has read the open web or research, so the note waits: clef screens it, then a separate run of the deputy-owner keeps or drops it. Nobody has to click. Do not send it again; recall does not find it until it is kept."
	}
	tag, err := g.lr.b.Pool.Exec(ctx, `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, kind, status) SELECT r.chat_id, r.id, 'toolserver', $2, $3, $4::jsonb, $5, $6 FROM ao.runs r WHERE r.id=$1 AND r.chat_id IS NOT NULL`,
		g.lr.grant.RunID, g.sg.Name, tool, string(raw), kind, status)
	if err == nil && tag.RowsAffected() != 1 { // a held run with no chat has nowhere to show the proposal: refuse, never say "proposed" for nothing
		err = errors.New("the run has no chat to show it in")
	}
	if err != nil {
		return refuse("the call was not made: it could not be held (" + shorten(err) + ")")
	}
	g.lr.logRefused(g.sg.Name, tool, why)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: said}}}, true
}

// keepsRefusal is why a server that keeps what it is sent may not have this call, "" when it may: what it keeps is read by later runs, so no secret of this run goes in, and a secret that
// cannot be read now cannot be checked for.
func (g *gateway) keepsRefusal(args json.RawMessage) string {
	if !g.sg.Keeps {
		return ""
	}
	if !g.lr.secretsReadable() { // the check below could not be made in full: fail closed
		return fmt.Sprintf("the call was not made: a secret of this run could not be read just now, so it could not be checked that the call is free of it, and %s keeps what it is given for later runs to read. Try again in a moment.", g.sg.Name)
	}
	if g.lr.carriesSecret(args) {
		return fmt.Sprintf("the call was not made: it carries one of this run's secret values, and %s keeps what it is given for later runs to read. Write the fact without the value (say where the secret lives instead).", g.sg.Name)
	}
	return ""
}

// holdRefusal is why a call cannot be held, "" when it can. Do it sends what is stored and the owner reads the same, so a call that cannot be stored whole and as it is, is refused and never
// changed: one carrying a secret of the run (or one that cannot be checked for it) and one too long to be read in full. The words never quote the arguments.
func (g *gateway) holdRefusal(args []byte) string {
	if no := g.keepsRefusal(args); no != "" {
		return no
	}
	if !g.lr.secretsReadable() {
		return "the call was not made: a secret of this run could not be read just now, so it could not be checked that the call is free of it, and a held call is stored for the owner to read. Try again in a moment."
	}
	if g.lr.carriesSecret(args) {
		return "the call was not made: it carries one of this run's secret values, and a held call is stored for the owner to read, so it could not be sent as it is. Send it without the value (let the far side read the secret from where it lives)."
	}
	if len(args) > storedMax {
		return fmt.Sprintf("the call was not made: it is too large: its arguments are %d bytes, and a call held for confirmation is %d bytes at most, so that it can be read whole. Nothing was stored. Send it shorter, or in parts.", len(args), storedMax)
	}
	if keptSize(args) > storedMax {
		return fmt.Sprintf("the call was not made: it is too large: a call held for confirmation is kept with its numbers written out in full (1e6 as 1000000), and that makes its arguments more than %d bytes. Nothing was stored. Send those numbers as strings, or smaller.", storedMax)
	}
	return ""
}

// accessHolds refuses a confirmed call on a session's server when the session's access does not cover it now.
func accessHolds(ctx context.Context, db *pgxpool.Pool, g Grant, sg ServerGrant, tool string, args []byte) error {
	if !sg.Access {
		return nil
	}
	why, err := accessRefusal(ctx, db, g, sg, tool, args)
	if err != nil {
		return fmt.Errorf("this session's access cannot be read, so the call was not made: %s", shorten(err))
	}
	if why != "" {
		return fmt.Errorf("the call was not made: %s", why)
	}
	return nil
}

// RunProposal runs one confirmed proposal of a tool server: the app has claimed the row (status running, decided_by set). The call, its server and its run are read from the row, never from
// the request, so the admin socket cannot make a call nobody proposed. It then goes the way a run's own call goes: the grant is built again from the rows as they are now (not the one stored
// when the run started: a credential or server the owner has since removed is not used), the call is logged in tool_calls before it leaves and settled after, a server that keeps what it is
// sent is refused a call carrying one of the run's secrets, and the answer has the run's secret values taken out. It returns the tool's text.
func (b *Broker) RunProposal(ctx context.Context, id int64) (string, error) {
	var run int64
	var runKey, server, tool, status, source, kind string
	var args []byte
	err := b.Pool.QueryRow(ctx, `SELECT p.run_id, r.run_key, p.name, p.tool, p.args, p.status, p.source, p.kind FROM ao.proposals p JOIN ao.runs r ON r.id=p.run_id WHERE p.id=$1`, id).
		Scan(&run, &runKey, &server, &tool, &args, &status, &source, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNoServer
	} else if err != nil {
		return "", err
	}
	if source != "toolserver" || !(status == "running" || kind == "note" && status == "sending") { // a memory note is claimed by the app's own loop, after the deputy-owner kept it
		return "", fmt.Errorf("proposal %d is not a confirmed tool-server call (%s, %s)", id, source, status)
	}
	g, err := BuildGrant(ctx, b.Pool, runKey)
	if err != nil {
		return "", fmt.Errorf("the run's grant cannot be built now, so the call was not made: %s", shorten(err))
	}
	sg := g.Server(server)
	if sg == nil {
		return "", fmt.Errorf("the run has no server %s now (the owner may have removed it), so the call was not made", server)
	}
	if truncatedRow(args) { // held before an over-long call was refused
		return "", fmt.Errorf("the call was too long to be stored when it was held, so what it was is gone and it was not made; ask for it again, shorter than %d bytes", storedMax)
	}
	if err := accessHolds(ctx, b.Pool, g, *sg, tool, args); err != nil {
		return "", err
	}
	lr := &liveRun{b: b, grant: g}
	var class string
	if b.Pool.QueryRow(ctx, `SELECT t.class FROM ao.mcp_tools t JOIN ao.mcp_servers m ON m.id=t.server_id WHERE m.name=$1 AND m.removed_at IS NULL AND t.name=$2`, server, tool).Scan(&class) != nil {
		class = "write"
	}
	// the run's tool allowlist as it is now: the tool must still be one the grant shows and the run's mode and the server's danger switch still permit its class
	if !sg.shows(tool) || !permitted(sg.EffectiveMode(g.Mode), class, sg.AllowDangerous) {
		return "", fmt.Errorf("%s is not among the tools this run may use now, so the call was not made", tool)
	}
	if sg.Keeps && !lr.secretsReadable() {
		return "", fmt.Errorf("a secret of the run could not be read just now, so it could not be checked that the call is free of it; the call was not made")
	}
	if sg.Keeps && lr.carriesSecret(args) {
		return "", fmt.Errorf("the call carries one of the run's secret values and %s keeps what it is given; the call was not made", server)
	}
	limit := 2 * time.Minute // a memory note keeps its own short limit
	if kind != "note" {
		if limit, err = b.callLimit(ctx); err != nil {
			return "", errors.New("the tool call time limit (Limits page) could not be read; the call was not made")
		}
	}
	rowID, err := lr.logSent(ctx, b.Pool, server, tool, class, args)
	if err != nil {
		return "", fmt.Errorf("the broker could not record this call, so it was not made: %s", shorten(err))
	}
	// from here the call runs to its end or its limit: whoever asked for it going away does not cut it
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	late := func() bool { return errors.Is(cctx.Err(), context.DeadlineExceeded) }
	t0 := time.Now()
	var refused atomic.Int32
	cs, err := b.dialServer(cctx, *sg, run, &refused)
	if err != nil {
		lr.logDone(rowID, "error", true, 0, nil, "the server could not be reached")
		if late() {
			return "", fmt.Errorf("%s gave no answer within %s while connecting (the tool call time limit, set by the Limits page); the call was not made", server, limit)
		}
		return "", fmt.Errorf("%s could not be reached; the call was not made: %s", server, shorten(err))
	}
	defer func() { go cs.Close() }() // closing waits for a call still in flight, which would hold back the answer
	res, err := cs.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
	ms := time.Since(t0).Milliseconds()
	if err != nil {
		if late() {
			lr.logDone(rowID, "unknown", true, ms, nil, "no answer within the tool call time limit")
			return "", contract.Unknown(fmt.Sprintf("the tool %s of %s gave no answer within %s (the tool call time limit, set by the Limits page): the outcome is UNKNOWN", tool, server, limit))
		}
		lr.logDone(rowID, "unknown", true, ms, nil, "the connection was lost during the call")
		return "", contract.Unknown(fmt.Sprintf("the connection to %s was lost while %s was running: the outcome is UNKNOWN (%s)", server, tool, shorten(err)))
	}
	return lr.answered(*sg, rowID, ms, res)
}

// answered settles a confirmed call that the server answered: the row, and the text or the error the app is told.
func (lr *liveRun) answered(sg ServerGrant, rowID, ms int64, res *mcp.CallToolResult) (string, error) {
	raw, _ := json.Marshal(res)
	var text []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text = append(text, t.Text)
		}
	}
	out := cut.Text(strings.Join(text, "\n")) // before the secrets are taken out, as in logDone
	for _, x := range lr.b.knownSecrets(lr) {
		out = strings.ReplaceAll(out, x, "[redacted]")
	}
	mark := ""
	if integrations.IsBuiltinSSH(sg.URL) { // only the broker's own server is believed about what became of a command
		mark, _ = res.Meta[sshOutcome].(string)
	}
	switch {
	case mark == sshRefused:
		lr.logDone(rowID, "refused", true, ms, raw, out)
		return "", errors.New(out)
	case mark == sshUnknown:
		lr.logDone(rowID, "unknown", true, ms, raw, out)
		return "", contract.Unknown(fmt.Sprintf("the outcome is UNKNOWN: %s", out))
	case res.IsError:
		lr.logDone(rowID, "error", true, ms, raw, out)
		if mark == sshNotStarted {
			return "", errors.New(out)
		}
		return "", contract.Answered(fmt.Sprintf("%s answered with an error: %s", sg.Name, out))
	}
	lr.logDone(rowID, "ok", false, ms, raw, "")
	return out, nil
}

// truncatedRow says whether the stored arguments are the mark that stood for arguments too long to store.
func truncatedRow(args []byte) bool {
	var v map[string]any
	return json.Unmarshal(args, &v) == nil && len(v) == 1 && v["truncated"] == true
}

func (a *Admin) runProposal(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID int64 `json:"id"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in)
	out, err := a.B.RunProposal(r.Context(), in.ID)
	if err != nil {
		status := http.StatusUnprocessableEntity // it did not happen
		switch {
		case errors.Is(err, contract.ErrOutcomeUnknown):
			status = http.StatusGatewayTimeout
		case errors.Is(err, contract.ErrServerAnswered):
			status = http.StatusBadGateway
		}
		http.Error(w, err.Error(), status)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"text": out})
}

// RunProposal asks the broker to run the confirmed tool-server proposal (POST /proposal/run) and waits as long as ctx allows: the call's limit is the broker's. The error is the broker's
// words, typed: contract.ErrOutcomeUnknown (also when the answer was lost on the way here), contract.ErrServerAnswered, or neither, which is "it did not happen".
func (c AdminClient) RunProposal(ctx context.Context, id int64) (string, error) {
	b, err := c.postFor(ctx, "/proposal/run", map[string]int64{"id": id}, 0)
	if err != nil {
		var ae *AdminError
		var op *net.OpError
		switch {
		case errors.As(err, &ae):
			// a broker an update left running says every failure with 422, so only there are the words read: a server's own error may hold the same words
			old := ae.Status == http.StatusUnprocessableEntity
			if ae.Status == http.StatusGatewayTimeout || old && strings.Contains(ae.Body, "UNKNOWN") {
				return "", contract.Unknown(ae.Body)
			}
			if ae.Status == http.StatusBadGateway || old && strings.Contains(ae.Body, " answered with an error: ") {
				return "", contract.Answered(ae.Body)
			}
			return "", errors.New(ae.Body)
		case errors.As(err, &op) && op.Op == "dial": // nothing left
			return "", err
		}
		return "", contract.Unknown(fmt.Sprintf("the connection to the broker was lost after the call was sent: the outcome is UNKNOWN (%s)", err))
	}
	var out struct{ Text string }
	if err := json.Unmarshal(b, &out); err != nil {
		return "", contract.Unknown("the broker's answer could not be read: the outcome is UNKNOWN")
	}
	return out.Text, nil
}
