package chat

// The owner's side of a session about a project (migration 0753): what the agent asked to reach, Allow, Refuse, Take back, the one click after research, the login typed into a request
// and the end of all of it. The broker reads ao.session_access before every call (pkg/broker accessRefusal); nothing here gives access any other way. A typed login goes to the vault
// and nowhere else: never into a message, a history row, an error or a log.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
)

// SecretStore writes and destroys a vault entry by one of its secret_refs names, through the broker (broker.CredentialVault).
type SecretStore interface {
	Write(ctx context.Context, name, value string, by int64) error
	Destroy(ctx context.Context, name string, by int64) error
}

// Keeper saves a login "for the project's agents": a credential of the project and the server's sign-in. It returns the server that has it: the same one, or, when other projects
// share it, the project's own copy.
type Keeper interface {
	Keep(ctx context.Context, by, serverID int64, project string, l Login) (int64, error)
}

// Login is what was typed into a request. Kind is integrations.SignInToken, SignInBasic or SignInSSHKey.
type Login struct {
	Kind       string
	Token      string
	User       string
	Password   string
	Key        string
	KnownHosts string // the request's, not typed: the host key shown with its fingerprint
	Keep       bool   // for the project's agents; else for this session only
}

// Fields are the vault fields of the login and their values.
func (l Login) Fields() (fields []string, values map[string]string, err error) {
	switch l.Kind {
	case integrations.SignInToken:
		fields, values = []string{"value"}, map[string]string{"value": strings.TrimSpace(l.Token)}
	case integrations.SignInBasic:
		fields, values = []string{"user", "password"}, map[string]string{"user": strings.TrimSpace(l.User), "password": l.Password}
	case integrations.SignInSSHKey:
		key := strings.TrimSpace(strings.ReplaceAll(l.Key, "\r\n", "\n")) + "\n"
		if _, err := ssh.ParsePrivateKey([]byte(key)); err != nil {
			return nil, nil, errors.New("that is not a private key the broker can use: paste the whole key file, without a passphrase")
		}
		fields, values = []string{integrations.SSHKeyField, "known_hosts"}, map[string]string{integrations.SSHKeyField: key, "known_hosts": l.KnownHosts}
	default:
		return nil, nil, errors.New("pick the kind of sign-in")
	}
	for _, f := range fields {
		if strings.TrimSpace(values[f]) == "" {
			return nil, nil, errors.New("fill in the whole login")
		}
	}
	return fields, values, nil
}

// AccessRequest is one request of a session, as the thread and the list at its top show it.
type AccessRequest struct {
	ID          int64
	Server      string
	Target      string // the project's target the server reaches; "" for none
	ReadOnly    bool   // the target is read only for agents
	SSH         bool
	SSHUser     string
	SSHHost     string
	Reason      string
	State       string // requested, allowed, refused, taken_back, ended
	RunID       int64
	At          time.Time
	DecidedAt   *time.Time
	NeedsLogin  bool // still waiting, and the server has no login: the request has the form
	MayLogin    bool // the form is offered (an HTTP or SSH server without a login)
	Fingerprint string
	Confirm     bool // allowed, and a research answer came since: it waits for one more click
	SessionOnly bool // a login typed for this session is in use
}

// What is what was asked, in words.
func (a AccessRequest) What() string {
	s := a.Server
	if a.Target != "" {
		s = a.Target + " (" + a.Server + ")"
	}
	if a.SSH && a.SSHHost != "" {
		return fmt.Sprintf("SSH as %s on %s through %s", a.SSHUser, a.SSHHost, s)
	}
	return s
}

// ErrAnswered is a request that is not waiting any more.
var ErrAnswered = errors.New("that request is not waiting any more; reload the page")

// AccessLine starts every line of the thread that is about the session's access (decisions() tells the agent by it).
const AccessLine = "Access: "

// SourceLine starts the line that says a run works without the source project's files, and why. It is a notice beside the turn, not its end and not a failure.
const SourceLine = "Working without source:"

const requestsSQL = `SELECT a.id, s.name, coalesce(t.name,''), coalesce(NOT t.may_change, false), coalesce(s.url,'')=ANY($2::text[]), a.ssh_user, a.ssh_host, a.reason, a.state, coalesce(a.run_id,0), a.requested_at, a.decided_at,
	s.transport='http' AND s.rw_secret_ref_id IS NULL AND s.ro_secret_ref_id IS NULL AND s.cred_path IS NULL, a.fingerprint, a.confirmed_research < ch.research_seq, a.cred_ref_id IS NOT NULL
	FROM ao.session_access a JOIN ao.chats ch ON ch.id=a.chat_id JOIN ao.mcp_servers s ON s.id=a.server_id
	LEFT JOIN LATERAL (SELECT name, may_change FROM ao.project_targets WHERE project_id=ch.project_id AND tool_server_id=a.server_id AND removed_at IS NULL ORDER BY id LIMIT 1) t ON true
	WHERE a.chat_id=$1 `

func (c *Chats) requests(ctx context.Context, chatID int64, where string, args ...any) ([]AccessRequest, error) {
	rows, err := c.R.DB.Query(ctx, requestsSQL+where+` ORDER BY a.id`, append([]any{chatID, []string{integrations.BuiltinSSH, integrations.BuiltinSSHListed}}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccessRequest
	for rows.Next() {
		var a AccessRequest
		var noLogin, behind, typed bool
		if err := rows.Scan(&a.ID, &a.Server, &a.Target, &a.ReadOnly, &a.SSH, &a.SSHUser, &a.SSHHost, &a.Reason, &a.State, &a.RunID, &a.At, &a.DecidedAt, &noLogin, &a.Fingerprint, &behind, &typed); err != nil {
			return nil, err
		}
		a.MayLogin = a.State == "requested" && noLogin
		a.NeedsLogin = a.MayLogin && a.SSH
		a.Confirm = a.State == "allowed" && behind
		a.SessionOnly = a.State == "allowed" && typed
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	on, err := c.goesOnAfterResearch(ctx)
	if err != nil {
		return nil, err
	}
	if on {
		for i := range out {
			out[i].Confirm = false
		}
	}
	return out, nil
}

// goesOnAfterResearch is the owner's switch that asks nothing after research.
func (c *Chats) goesOnAfterResearch(ctx context.Context) (bool, error) {
	return config.Get(ctx, store.SettingsUnit{DB: c.R.DB}.Read().Settings(), config.ToolServersAfterResearch.Key)
}

// Requests are all the session's requests, oldest first.
func (c *Chats) Requests(ctx context.Context, chatID int64) ([]AccessRequest, error) {
	return c.requests(ctx, chatID, "")
}

// deciding holds one decision or end of a session's access at a time (not the turn's lock: an answer may be under way).
func (c *Chats) deciding(chatID int64) func() {
	m, _ := c.decidingLocks.LoadOrStore(chatID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// accessRow is one request of the user's session, and the session's project.
func (c *Chats) accessRow(ctx context.Context, chatID, req, by int64) (a AccessRequest, project string, server int64, knownHosts string, err error) {
	if err = c.mine(ctx, chatID, by); err != nil {
		return
	}
	err = c.R.DB.QueryRow(ctx, `SELECT p.slug, a.server_id, a.known_hosts FROM ao.session_access a JOIN ao.chats ch ON ch.id=a.chat_id JOIN ao.projects p ON p.id=ch.project_id
		WHERE a.id=$1 AND a.chat_id=$2`, req, chatID).Scan(&project, &server, &knownHosts)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotYours
	}
	if err != nil {
		return
	}
	list, err := c.requests(ctx, chatID, `AND a.id=$3`, req)
	if err == nil && len(list) != 1 {
		err = ErrAnswered
	}
	if err == nil {
		a = list[0]
	}
	return
}

// signIn is what an allowed request signs in with: a session login's references, or the server a kept login is on.
type signIn struct {
	server     int64
	scheme     string
	cred, user *int64
	kept       bool
}

// takeLogin checks what the owner typed against what the request needs and stores it, for the session or for the project.
func (c *Chats) takeLogin(ctx context.Context, a AccessRequest, chatID, req, by, server int64, project, knownHosts string, l *Login) (signIn, error) {
	in := signIn{server: server}
	switch {
	case l == nil && a.NeedsLogin:
		return in, errors.New("this server has no login: type one into the request")
	case l == nil:
		return in, nil
	case !a.MayLogin:
		return in, errors.New("this server has a login already")
	case a.SSH != (l.Kind == integrations.SignInSSHKey):
		return in, errors.New("an SSH server takes a key, any other a token or a user and password")
	}
	login := *l
	login.KnownHosts = knownHosts
	fields, values, err := login.Fields()
	if err != nil {
		return in, err
	}
	if login.Keep {
		if c.Keeper == nil {
			return in, errors.New("a login cannot be kept on this instance")
		}
		in.server, err = c.Keeper.Keep(ctx, by, server, project, login)
		in.kept = err == nil
		return in, err
	}
	in.scheme = map[string]string{integrations.SignInToken: "fixed", integrations.SignInBasic: "basic", integrations.SignInSSHKey: "ssh_key"}[login.Kind]
	in.cred, in.user, err = c.storeSessionLogin(ctx, chatID, req, by, server, project, in.scheme, fields, values)
	return in, err
}

// Allow is the owner's click: the session may use the server until it ends or the access is taken back. l is the login typed into the request, nil for none. The agent's next answer
// is started here, and waits for a running one.
func (c *Chats) Allow(ctx context.Context, chatID, req, by int64, l *Login) error {
	unlock := c.deciding(chatID)
	defer unlock()
	a, project, server, knownHosts, err := c.accessRow(ctx, chatID, req, by)
	if err != nil {
		return err
	}
	if a.State != "requested" {
		return ErrAnswered
	}
	var open bool
	if err := c.R.DB.QueryRow(ctx, `SELECT ended_at IS NULL FROM ao.chats WHERE id=$1`, chatID).Scan(&open); err != nil || !open {
		return errors.Join(err, errors.New("the session ended; write in it to open it again"))
	}
	in, err := c.takeLogin(ctx, a, chatID, req, by, server, project, knownHosts, l)
	if err != nil {
		return err
	}
	server, scheme, cred, user, kept := in.server, in.scheme, in.cred, in.user, in.kept
	err = c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ao.session_access a SET state='allowed', server_id=$3, decided_by=$4, decided_at=now(), scheme=$5, cred_ref_id=$6, user_ref_id=$7, confirmed_research=ch.research_seq,
			pin=ao.server_pin($3) || CASE WHEN $8 AND EXISTS (SELECT 1 FROM ao.mcp_tools WHERE server_id=$3)
				THEN jsonb_build_object('read', (SELECT coalesce(jsonb_agg(name), '[]') FROM ao.mcp_tools WHERE server_id=$3 AND class='read')) ELSE '{}' END
			FROM ao.chats ch WHERE a.id=$1 AND a.chat_id=$2 AND ch.id=a.chat_id AND a.state='requested' AND ch.ended_at IS NULL`,
			req, chatID, server, by, scheme, cred, user, a.ReadOnly)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrAnswered
		}
		line := "allowed " + a.What() + " for this session"
		if a.ReadOnly {
			line += ", read only"
		}
		switch {
		case kept:
			var name string
			if err := tx.QueryRow(ctx, `SELECT name FROM ao.mcp_servers WHERE id=$1`, server).Scan(&name); err != nil {
				return err
			}
			line += ". The login is kept for the project's agents, on the server " + name
		case cred != nil:
			line += ". The login is for this session only"
		}
		return c.accessSaid(ctx, tx, chatID, by, "chat.access.allowed", line+".")
	})
	if err != nil {
		if cred != nil {
			err = errors.Join(err, c.destroySessionLogins(ctx, chatID, by, *cred))
		}
		return err
	}
	_, _, err = c.Send(ctx, chatID, by, fmt.Sprintf("access:%d", req), "I allowed "+a.What()+". Go on.")
	return err
}

// accessSaid puts a line about the session's access in the thread and the history.
func (c *Chats) accessSaid(ctx context.Context, tx pgx.Tx, chatID, by int64, action, line string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT id, 'system', $2, agent_id FROM ao.chats WHERE id=$1`, chatID, AccessLine+line); err != nil {
		return err
	}
	return history(ctx, tx, chatID, by, action, "access: "+line)
}

// storeSessionLogin writes a login for one session: its rows marked with the session, then the values into the vault. A failure leaves nothing in the vault, or rows the session's end destroys.
func (c *Chats) storeSessionLogin(ctx context.Context, chatID, req, by, server int64, project, scheme string, fields []string, values map[string]string) (cred, user *int64, err error) {
	if c.Vault == nil {
		return nil, nil, errors.New("no broker is connected to this instance, so a login cannot be stored")
	}
	path := fmt.Sprintf("projects/%s/session-%d-%d-%d", project, chatID, server, req) // flat: the delete of a project removes no folder (pkg/broker purge.go)
	kind := integrations.ClassTool
	if scheme == "ssh_key" {
		kind = integrations.ClassBroker
	}
	ids := map[string]int64{}
	err = c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		for _, f := range fields {
			// a row of an earlier try for this request is used again
			var id int64
			err := tx.QueryRow(ctx, `SELECT id FROM ao.secret_refs WHERE name=$1 AND session_chat=$2 AND removed_at IS NULL`, path+"/"+f, chatID).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				err = tx.QueryRow(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, kind, label, created_by, session_chat) VALUES ($1,$2,$3,$4,'login of one chat session',$5,$6) RETURNING id`,
					path+"/"+f, path, f, string(kind), by, chatID).Scan(&id)
			}
			if err != nil {
				return err
			}
			ids[f] = id
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, f := range fields {
		if err := c.Vault.Write(ctx, path+"/"+f, values[f], by); err != nil {
			return nil, nil, errors.Join(fmt.Errorf("the login was not stored: %w", err), c.destroySessionLogins(ctx, chatID, by, ids[fields[0]]))
		}
	}
	switch scheme {
	case "basic":
		p, u := ids["password"], ids["user"]
		return &p, &u, nil
	default:
		id := ids[fields[0]]
		return &id, nil, nil
	}
}

// destroySessionLogins destroys the vault entries of the session's logins (only the entry of the row one, when it is not 0), every version, and marks their rows removed. A row
// stays until the vault said the entry is gone, so a failure is tried again.
func (c *Chats) destroySessionLogins(ctx context.Context, chatID, by, one int64) error {
	rows, err := c.R.DB.Query(ctx, `SELECT DISTINCT ON (bao_path) name, bao_path FROM ao.secret_refs WHERE session_chat=$1 AND removed_at IS NULL
		AND ($2::bigint=0 OR bao_path=(SELECT bao_path FROM ao.secret_refs WHERE id=$2)) ORDER BY bao_path, id`, chatID, one)
	if err != nil {
		return err
	}
	type entry struct{ Name, Path string }
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[entry])
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if c.Vault == nil {
			return errors.New("no broker is connected, so a login of the session is not destroyed yet")
		}
		if err := c.Vault.Destroy(ctx, e.Name, by); err != nil {
			errs = append(errs, fmt.Errorf("a login of the session is not destroyed yet: %w", err))
			continue
		}
		if _, err := c.R.DB.Exec(ctx, `UPDATE ao.secret_refs SET removed_at=now() WHERE session_chat=$1 AND bao_path=$2 AND removed_at IS NULL`, chatID, e.Path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Refuse answers a request with no; nothing is started.
func (c *Chats) Refuse(ctx context.Context, chatID, req, by int64) error {
	return c.close(ctx, chatID, req, by, "requested", "refused", "refused", "Nothing was reached.")
}

// TakeBack takes an allowed access back: the next call is refused, in the middle of an answer too.
func (c *Chats) TakeBack(ctx context.Context, chatID, req, by int64) error {
	return c.close(ctx, chatID, req, by, "allowed", "taken_back", "taken back:", "Commands already sent cannot be called back.")
}

func (c *Chats) close(ctx context.Context, chatID, req, by int64, from, to, word, after string) error {
	unlock := c.deciding(chatID)
	defer unlock()
	a, _, _, _, err := c.accessRow(ctx, chatID, req, by)
	if err != nil {
		return err
	}
	return c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ao.session_access SET state=$3, decided_by=$4, decided_at=coalesce(decided_at, now()), closed_at=now() WHERE id=$1 AND chat_id=$2 AND state=$5`, req, chatID, to, by, from)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrAnswered
		}
		if err := c.accessSaid(ctx, tx, chatID, by, "chat.access."+to, word+" "+a.What()+". "+after); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify('ao_broker','')`) // the broker closes what is open
		return err
	})
}

// Confirm is the one click after research: every allowed server of the session is used again.
func (c *Chats) Confirm(ctx context.Context, chatID, by int64) error {
	if err := c.mine(ctx, chatID, by); err != nil {
		return err
	}
	unlock := c.deciding(chatID)
	defer unlock()
	list, err := c.requests(ctx, chatID, `AND a.state='allowed'`)
	if err != nil {
		return err
	}
	var what []string
	for _, a := range list {
		if a.Confirm {
			what = append(what, a.What())
		}
	}
	if len(what) == 0 {
		return ErrAnswered
	}
	return c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ao.session_access a SET confirmed_research=ch.research_seq FROM ao.chats ch WHERE ch.id=a.chat_id AND a.chat_id=$1 AND a.state='allowed'`, chatID); err != nil {
			return err
		}
		return c.accessSaid(ctx, tx, chatID, by, "chat.access.confirmed", "go on after research using "+strings.Join(what, ", ")+".")
	})
}

// EndAccess is the session's end (an Ender of Chats.OnEnd): every access and open request is closed and every login typed for the session destroyed. Safe to repeat.
func (c *Chats) EndAccess(ctx context.Context, chatID int64) error {
	unlock := c.deciding(chatID)
	defer unlock()
	tag, err := c.R.DB.Exec(ctx, `UPDATE ao.session_access SET state='ended', closed_at=now() WHERE chat_id=$1 AND state IN ('requested','allowed')`, chatID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := c.R.DB.Exec(ctx, `SELECT pg_notify('ao_broker','')`); err != nil {
			return err
		}
	}
	var by int64
	if err := c.R.DB.QueryRow(ctx, `SELECT coalesce(ended_by, created_by) FROM ao.chats WHERE id=$1`, chatID).Scan(&by); err != nil {
		return err
	}
	return c.destroySessionLogins(ctx, chatID, by, 0)
}
