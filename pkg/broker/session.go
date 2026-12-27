package broker

// A chat session about a project (migration 0753): no call goes to one of the project's servers without the owner's one click for that server in that session. The agent asks with the
// factory tool request_access, the owner answers in the thread (the app writes ao.session_access), and accessRefusal below is the ONE rule that every call passes, the gateway's and a
// confirmed Do it alike. It is read from the database at each call, so Take back and the session's end count at once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
)

const requestAccessTool = "request_access"

func init() {
	factoryTools[requestAccessTool] = factoryDef{"Ask the owner to let this session use one of the project's servers. It shows in the thread with the server, your reason, Allow and Refuse; nothing is reached until Allow. server is the name ready.md gives; reason says what you want to do there, in plain words. For an SSH server also ssh_user and ssh_host (with :port when not 22): each user and host is its own request. Never ask for a password, key or token in a message: the request has its own form for a login.",
		`{"type":"object","properties":{"server":{"type":"string","maxLength":100},"reason":{"type":"string","maxLength":600},"ssh_user":{"type":"string","maxLength":32},"ssh_host":{"type":"string","maxLength":260}},"required":["server","reason"]}`,
		(*liveRun).requestAccess}
}

// SSHHost is a host as access is given and compared: host:port, lower case, port 22 when none is named.
func SSHHost(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	host, port := s, "22"
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, port)
}

// sshTargetOf reads user and host from the arguments of a call of the SSH tool.
func sshTargetOf(sg ServerGrant, args json.RawMessage) (user, host string) {
	if !integrations.IsBuiltinSSH(sg.URL) {
		return "", ""
	}
	var in struct{ Host, User string }
	json.Unmarshal(args, &in)
	return in.User, SSHHost(in.Host)
}

// accessRefusal says why the session may not call this tool of the server now, "" when it may. An error is a rule that could not be read: the call is not made.
func accessRefusal(ctx context.Context, q *pgxpool.Pool, g Grant, sg ServerGrant, tool string, args json.RawMessage) (string, error) {
	user, host := sshTargetOf(sg, args)
	what := sg.Name
	if host != "" {
		what = fmt.Sprintf("%s (%s on %s)", sg.Name, user, host)
	}
	ask := fmt.Sprintf("this session has no access to %s; ask for it with %s and wait for the owner's Allow", what, requestAccessTool)
	var state, login string
	var samePin, current, ended bool
	var readTools []string
	err := q.QueryRow(ctx, `SELECT a.state, coalesce(a.pin - 'read' = ao.server_pin(a.server_id), false), a.pin->'read', coalesce(c.name,''), a.confirmed_research >= ch.research_seq, ch.ended_at IS NOT NULL
		FROM ao.session_access a JOIN ao.chats ch ON ch.id=a.chat_id LEFT JOIN ao.secret_refs c ON c.id=a.cred_ref_id
		WHERE a.chat_id=$1 AND a.server_id=$2 AND a.ssh_user=$3 AND a.ssh_host=$4 ORDER BY a.id DESC LIMIT 1`, g.SessionChat, sg.ID, user, host).
		Scan(&state, &samePin, &readTools, &login, &current, &ended)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ask, nil
	case err != nil:
		return "", err
	case ended:
		return "the session ended, and its access with it", nil
	case state == "requested":
		return fmt.Sprintf("the owner has not answered the request for %s yet; nothing was done", what), nil
	case state == "refused":
		return fmt.Sprintf("the owner refused access to %s", what), nil
	case state == "taken_back":
		return fmt.Sprintf("the owner took back the access to %s", what), nil
	case state != "allowed":
		return ask, nil
	case !samePin:
		return fmt.Sprintf("%s was changed since the owner allowed it (address or sign-in); ask again with %s", what, requestAccessTool), nil
	case host == "" && login != "" && (sg.Cred == nil || sg.Cred.Name != login):
		return fmt.Sprintf("the login given for %s reaches the next answer of this session, not this one; end this answer", what), nil
	case sg.ReadOnly && readTools != nil && !slices.Contains(readTools, tool):
		return fmt.Sprintf("%s is allowed read only and %s was not a read tool when the owner allowed it", what, tool), nil
	}
	if !current {
		on, err := config.Get(ctx, store.SettingsUnit{DB: q}.Read().Settings(), config.ToolServersAfterResearch.Key)
		if err != nil || !on {
			return "a research answer reached this session after the owner allowed " + what + "; it waits for one more click in the thread, and nothing was done", nil
		}
	}
	return "", nil
}

// sessionRef reads a login that was typed for one session: given to that session's runs only.
func sessionRef(ctx context.Context, q Querier, id, chat int64, project string) (*SecretRef, error) {
	var sr SecretRef
	var path string
	if err := q.QueryRow(ctx, `SELECT name, bao_path, bao_field, kind FROM ao.secret_refs WHERE id=$1 AND session_chat=$2 AND removed_at IS NULL`, id, chat).Scan(&sr.Name, &path, &sr.Field, &sr.Kind); err != nil {
		return nil, err
	}
	var err error
	if sr.Mount, sr.Path, err = splitPath(path); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(path, "projects/"+project+"/") {
		return nil, fmt.Errorf("%w: the login %s is not one of this project", errRefused, sr.Name)
	}
	return &sr, nil
}

// addSessionLogins puts the logins typed for this session on the servers they were typed for. A login is only on the grant once its access is allowed.
func addSessionLogins(ctx context.Context, q Querier, g *Grant) error {
	for i := range g.Servers {
		sg := &g.Servers[i]
		if !sg.Access {
			continue
		}
		sg.Chat = g.SessionChat
		rows, err := q.Query(ctx, `SELECT scheme, cred_ref_id, user_ref_id FROM ao.session_access WHERE chat_id=$1 AND server_id=$2 AND state='allowed' AND cred_ref_id IS NOT NULL ORDER BY id`, g.SessionChat, sg.ID)
		if err != nil {
			return err
		}
		type login struct {
			scheme string
			cred   int64
			user   *int64
		}
		var all []login
		for rows.Next() {
			var l login
			if err := rows.Scan(&l.scheme, &l.cred, &l.user); err != nil {
				rows.Close()
				return err
			}
			all = append(all, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, l := range all {
			ref, err := sessionRef(ctx, q, l.cred, g.SessionChat, g.Project)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			} else if err != nil {
				return err
			}
			sg.Logins = append(sg.Logins, ref) // every login is redacted, whichever is presented
			if integrations.IsBuiltinSSH(sg.URL) {
				continue // a key is one user's on one host: chosen at the call (sshLogin), never the server's own
			}
			sg.Cred, sg.Scheme, sg.User = ref, l.scheme, nil
			if l.user != nil {
				if sg.User, err = sessionRef(ctx, q, *l.user, g.SessionChat, g.Project); err != nil {
					return err
				}
				sg.Logins = append(sg.Logins, sg.User)
			}
		}
	}
	return nil
}

// sshLogin is the key of one user and host of a session: the one typed for that request, else the server's own.
func (b *Broker) sshLogin(ctx context.Context, sg ServerGrant, user, host string) (ServerGrant, error) {
	var id int64
	err := b.Pool.QueryRow(ctx, `SELECT cred_ref_id FROM ao.session_access WHERE chat_id=$1 AND server_id=$2 AND ssh_user=$3 AND ssh_host=$4 AND state='allowed' AND cred_ref_id IS NOT NULL`, sg.Chat, sg.ID, user, host).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return sg, nil
	} else if err != nil {
		return sg, err
	}
	for _, r := range sg.Logins {
		var name string
		if err := b.Pool.QueryRow(ctx, `SELECT name FROM ao.secret_refs WHERE id=$1`, id).Scan(&name); err != nil {
			return sg, err
		}
		if r.Name == name {
			sg.Cred, sg.Scheme = r, integrations.SignInSSHKey
			return sg, nil
		}
	}
	return sg, fmt.Errorf("the key given for %s reaches the next answer of this session, not this one", sg.Name)
}

// requestAccess writes the request the owner answers in the thread. It reaches nothing with a login: for an SSH server without one it reads the host's key, which the owner is shown.
func (lr *liveRun) requestAccess(ctx context.Context, _ int64, args json.RawMessage) (string, error) {
	var in struct {
		Server  string `json:"server"`
		Reason  string `json:"reason"`
		SSHUser string `json:"ssh_user"`
		SSHHost string `json:"ssh_host"`
	}
	if err := decodeReq(args, &in, "reason", &in.Reason); err != nil {
		return "", err
	}
	chat := lr.grant.SessionChat
	if chat == 0 {
		return "", errors.New("only a chat session about a project asks for access")
	}
	sg := lr.grant.Server(in.Server)
	if sg == nil || !sg.Access {
		for _, w := range lr.grant.LeftOut {
			if strings.HasPrefix(w, in.Server+": ") {
				return "", fmt.Errorf("%s cannot be used until the owner repairs it on its page (/integrations/tools): %s", in.Server, strings.TrimPrefix(w, in.Server+": "))
			}
		}
		return "", fmt.Errorf("%q is not a server of this session's project that needs access", in.Server)
	}
	if lr.carriesSecret(args) {
		return "", errors.New("the request carries a secret value; write what you want to do without it")
	}
	user, host, knownHosts, fingerprint := "", "", "", ""
	if integrations.IsBuiltinSSH(sg.URL) {
		user, host = in.SSHUser, SSHHost(in.SSHHost)
		if !sshUserRe.MatchString(user) || host == "" || strings.ContainsAny(host, " \t\n/@") {
			return "", errors.New("for an SSH server give ssh_user (a plain user name) and ssh_host (a name or address, with :port when not 22)")
		}
		if err := refuseNeverHost(ctx, lr.b.Pool, sg.Name, "ssh://"+host); err != nil {
			return "", err
		}
		dial, err := lr.b.sshTarget(ctx, host)
		if err != nil {
			return "", err
		}
		if sg.Cred == nil {
			if knownHosts, fingerprint, err = scanHostKey(ctx, host, dial); err != nil {
				return "", err
			}
		}
	}
	// an access the owner allowed to a server that was changed since is closed, so it can be asked again
	if _, err := lr.b.Pool.Exec(ctx, `UPDATE ao.session_access SET state='ended', closed_at=now() WHERE chat_id=$1 AND server_id=$2 AND ssh_user=$3 AND ssh_host=$4 AND state='allowed' AND pin - 'read' IS DISTINCT FROM ao.server_pin(server_id)`,
		chat, sg.ID, user, host); err != nil {
		return "", err
	}
	var state string
	err := lr.b.Pool.QueryRow(ctx, `SELECT state FROM ao.session_access WHERE chat_id=$1 AND server_id=$2 AND ssh_user=$3 AND ssh_host=$4 AND state IN ('requested','allowed')`, chat, sg.ID, user, host).Scan(&state)
	if err == nil {
		if state == "allowed" {
			return "this session already has that access", nil
		}
		return "that request is already in the thread; the owner has not answered it", nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if _, err := lr.b.Pool.Exec(ctx, `INSERT INTO ao.session_access(chat_id, server_id, ssh_user, ssh_host, reason, run_id, known_hosts, fingerprint) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		chat, sg.ID, user, host, strings.TrimSpace(in.Reason), lr.grant.RunID, knownHosts, fingerprint); err != nil {
		return "", err
	}
	return "asked; the request is in the thread with Allow and Refuse. Nothing is reached until the owner allows it. Say what you asked for and end your answer: after Allow you are started again.", nil
}

// scanHostKey reads the key a host shows, without signing in: what the owner accepts with Allow.
func scanHostKey(ctx context.Context, host, dial string) (knownHosts, fingerprint string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", dial)
	if err != nil {
		return "", "", fmt.Errorf("cannot reach %s: %w", host, err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	var key ssh.PublicKey
	seen := errors.New("key seen")
	_, _, _, err = ssh.NewClientConn(conn, host, &ssh.ClientConfig{User: "key-scan", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error { key = k; return seen }})
	if key == nil {
		return "", "", fmt.Errorf("%s showed no SSH host key: %w", host, err)
	}
	return knownhosts.Line([]string{knownhosts.Normalize(host)}, key) + "\n", ssh.FingerprintSHA256(key), nil
}

// closeTakenBack closes the connections of a live run to servers its session no longer has any access to (Take back, the session's end). The calls are already refused by
// accessRefusal; this ends what is open. Close waits for calls in flight, so it runs on its own.
func (b *Broker) closeTakenBack(ctx context.Context) {
	b.mu.Lock()
	var runs []*liveRun
	for _, lr := range b.runs {
		if lr.grant.SessionChat != 0 {
			runs = append(runs, lr)
		}
	}
	b.mu.Unlock()
	for _, lr := range runs {
		lr.gws.Range(func(_, v any) bool {
			g := v.(*gateway)
			if g.sg.Access && !g.mayConnect(ctx) {
				go g.drop()
			}
			return true
		})
	}
}

// mayConnect: a server of a session is connected to (its login used, its tools listed) only while the session has an allowed access to it.
func (g *gateway) mayConnect(ctx context.Context) bool {
	if !g.sg.Access {
		return true
	}
	var ok bool
	err := g.lr.b.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.session_access a JOIN ao.chats ch ON ch.id=a.chat_id WHERE a.chat_id=$1 AND a.server_id=$2 AND a.state='allowed' AND ch.ended_at IS NULL
		AND a.pin - 'read' = ao.server_pin(a.server_id))`, g.lr.grant.SessionChat, g.sg.ID).Scan(&ok)
	return err == nil && ok
}

func (g *gateway) drop() {
	g.mu.Lock()
	up := g.up
	g.up, g.front = nil, nil
	g.mu.Unlock()
	if up != nil {
		up.Close()
	}
}
