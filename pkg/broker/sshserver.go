package broker

// The built-in SSH tool server (slice 9B): an MCP server the broker serves itself, at the address integrations.BuiltinSSH. The gateway reaches it through an in-memory MCP connection
// where it would dial a network address, so a call goes the same way as to any server: the run's grant and class filter, the tool_calls row before and after, the credential read from the
// vault for the call. The key and known_hosts are fields of one tool credential and are used here only; the run is given the command's output.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
)

const (
	sshToolName     = "run"
	sshKnownHostsFd = "known_hosts"
)

var sshUserRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,31}$`)

// dialSSH connects a client to a fresh built-in SSH server (what dialServer does for the builtin address).
func (b *Broker) dialSSH(ctx context.Context, sg ServerGrant, run int64) (*mcp.ClientSession, error) {
	if !sg.Access && (sg.Cred == nil || sg.Scheme != integrations.SignInSSHKey) { // in a session the key may be one of its own, chosen at the call (sshLogin)
		return nil, fmt.Errorf("%w: %s has no SSH key", errCredential, sg.Name)
	}
	if err := sg.credentialFitsScheme(); err != nil {
		return nil, fmt.Errorf("%w: %v", errCredential, err)
	}
	ct, st := mcp.NewInMemoryTransports()
	if _, err := b.sshServer(sg, run).Connect(context.WithoutCancel(ctx), st, nil); err != nil {
		return nil, err
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "ao-broker-gateway", Version: "1"}, nil)
	return c.Connect(ctx, ct, nil)
}

// sshServer is the MCP server with the one tool `run`. The tool is not marked read-only, so a new server starts with it classed write (gateway recordTools).
func (b *Broker) sshServer(sg ServerGrant, run int64) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "ao-ssh", Version: "1"}, nil)
	schema := json.RawMessage(`{"type":"object","additionalProperties":false,"required":["host","user","command"],"properties":{` +
		`"host":{"type":"string","description":"The host to run on: a name or address, with :port if it is not 22. It must be in the known_hosts of the server's credential."},` +
		`"user":{"type":"string","description":"The user to sign in as."},` +
		`"command":{"type":"string","description":"The command line the remote shell runs."}}}`)
	s.AddTool(&mcp.Tool{Name: sshToolName, Description: "Run one command on a host over SSH, signed in with the key Paranoia holds for it. Returns the exit status, stdout and stderr (bounded; see the Limits page).", InputSchema: schema},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return b.sshCall(ctx, sg, run, req.Params.Arguments), nil
		})
	return s
}

// sshSettings are the owner's bounds, read for each call so a change on the Limits page is the next call's.
func (b *Broker) sshSettings(ctx context.Context) (sshLimits, error) {
	src := poolSettings{b.Pool}
	secs, e1 := config.Must(ctx, src, config.SSHTimeoutSeconds)
	kib, e2 := config.Must(ctx, src, config.SSHOutputKiB)
	if err := errors.Join(e1, e2); err != nil || secs < 1 || kib < 1 {
		return sshLimits{}, errors.New("the SSH limits on the Limits page are not set; set them there")
	}
	return sshLimits{Timeout: time.Duration(secs) * time.Second, MaxOutput: kib * 1024}, nil
}

// poolSettings reads ao.settings as a config.Source.
type poolSettings struct{ q Querier }

func (p poolSettings) Lookup(ctx context.Context, name string) ([]byte, bool, error) {
	var raw []byte
	err := p.q.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key=$1`, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// What the built-in server says of a failed call, in the result's _meta (RunProposal reads it): a command that never started, or one of which nobody knows how it ended.
const (
	sshOutcome    = "paranoia/outcome"
	sshNotStarted = "not-started"
	sshUnknown    = "unknown"
	sshRefused    = "refused" // the server's list of allowed commands does not allow it
)

func sshNotRun(why string) *mcp.CallToolResult {
	res := toolError(why)
	res.Meta = mcp.Meta{sshOutcome: sshNotStarted}
	return res
}

func (b *Broker) sshCall(ctx context.Context, sg ServerGrant, run int64, args json.RawMessage) *mcp.CallToolResult {
	var in struct{ Host, User, Command string }
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Host) == "" || strings.TrimSpace(in.Command) == "" || strings.ContainsRune(in.Command, 0) {
		return sshNotRun("run needs a host, a user and a command")
	}
	if !sshUserRe.MatchString(in.User) {
		return sshNotRun("the user name is not a plain user name")
	}
	if strings.ContainsAny(in.Host, " \t\n/@") {
		return sshNotRun("the host is not a host name or address")
	}
	command, err := b.allowedCommand(ctx, sg.Name, in.Command) // before the vault, DNS and the connection; this covers a call the owner confirmed (RunProposal)
	if err != nil {
		res := toolError(err.Error())
		res.Meta = mcp.Meta{sshOutcome: sshRefused}
		return res
	}
	if b.Pool != nil {
		if err := refuseNeverHost(ctx, b.Pool, sg.Name, "ssh://"+in.Host); err != nil {
			return sshNotRun(err.Error())
		}
	}
	dial, err := b.sshTarget(ctx, in.Host)
	if err != nil {
		return sshNotRun(err.Error())
	}
	lim, err := b.sshSettings(ctx)
	if err != nil {
		return sshNotRun(err.Error())
	}
	if sg.Access {
		if sg, err = b.sshLogin(ctx, sg, in.User, SSHHost(in.Host)); err != nil {
			return sshNotRun(err.Error())
		}
	}
	if sg.Cred == nil || sg.Scheme != integrations.SignInSSHKey || sg.credentialFitsScheme() != nil {
		return sshNotRun(fmt.Sprintf("%s has no SSH key", sg.Name))
	}
	key, kerr := b.Vault.Read(ctx, sg.Cred.Mount, sg.Cred.Path, sg.Cred.Field)
	kh, herr := b.Vault.Read(ctx, sg.Cred.Mount, sg.Cred.Path, sshKnownHostsFd)
	if kerr != nil || herr != nil || key == "" || kh == "" {
		return sshNotRun(fmt.Sprintf("the credential of %s has no usable %s and %s in the vault", sg.Name, integrations.SSHKeyField, sshKnownHostsFd))
	}
	if err := b.noteUse(ctx, sg.Cred, run, "ssh as "+in.User+" to "+in.Host); err != nil { // audited before the key is used: no record, no call
		return sshNotRun(err.Error())
	}
	res, err := sshRun(ctx, []byte(key), []byte(kh), in.Host, dial, in.User, command, lim)
	if errors.Is(err, contract.ErrOutcomeUnknown) {
		lost := toolError(err.Error())
		lost.Meta = mcp.Meta{sshOutcome: sshUnknown}
		return lost
	} else if err != nil {
		return sshNotRun(err.Error())
	}
	return sshResultOf(res, lim)
}

// sshResultOf is the answer a run is given: the exit status, the streams, and a line each for a command that was cut short.
func sshResultOf(r sshResult, lim sshLimits) *mcp.CallToolResult {
	var sb strings.Builder
	fmt.Fprintf(&sb, "exit status: %d\n", r.ExitCode)
	if r.TimedOut {
		fmt.Fprintf(&sb, "the command was ended after %s (Limits page: SSH command time limit)\n", lim.Timeout)
	}
	if r.Truncated {
		fmt.Fprintf(&sb, "the command wrote more than %d bytes and was ended; this is the first %d (Limits page: SSH output kept)\n", lim.MaxOutput, lim.MaxOutput)
	}
	fmt.Fprintf(&sb, "--- stdout ---\n%s\n--- stderr ---\n%s\n", r.Stdout, r.Stderr)
	res := &mcp.CallToolResult{IsError: r.ExitCode != 0 || r.TimedOut, Content: []mcp.Content{&mcp.TextContent{Text: sb.String()}}}
	if r.TimedOut || r.Truncated { // ended by us halfway
		res.Meta = mcp.Meta{sshOutcome: sshUnknown}
	}
	return res
}
