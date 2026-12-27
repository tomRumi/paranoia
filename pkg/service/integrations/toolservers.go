package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// ServerChecker is the broker's check of an HTTP tool server (broker.AdminClient.CheckServer): ONE tools/list with the credential a run of the project would present. It
// records the names the server offers, so the page can class them; problem is why it could not, in words. err is a broker that does not answer.
type ServerChecker interface {
	CheckServer(ctx context.Context, server, project string) (tools []string, class, problem string, err error)
}

// NeverList is the never-list rule (pkg/ready NeverHosts and NeverHit, wired by cmd/ao): hit is the entry a host is, covers or sits under.
type NeverList interface {
	NeverHit(ctx context.Context, host string) (entry string, hit bool, err error)
}

// ToolServers is the service behind Resources → Tool servers, the one place a tool server is added, edited, checked and removed (design M3 §7.3), and behind every
// picker of tool servers (an environment's ticks, a project's slots).
type ToolServers struct {
	UoW     integrations.UnitOfWork
	Checker ServerChecker // nil: no broker on this instance; Check says so in words
	Never   NeverList     // the never list; nil: an HTTP server cannot be saved (the list cannot be read), as a run would not start
	OAuth   OAuthBroker   // nil: no broker on this instance; an OAuth server cannot be connected
	Now     func() time.Time

	connects connectStates
}

func (s *ToolServers) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// List is every server, with its uses.
func (s *ToolServers) List(ctx context.Context) ([]integrations.ToolServer, error) {
	return s.UoW.Read().ToolServers().List(ctx)
}

// Get is one server.
func (s *ToolServers) Get(ctx context.Context, name string) (integrations.ToolServer, error) {
	return s.UoW.Read().ToolServers().Get(ctx, name)
}

// Scopes is every project, for the scope select.
func (s *ToolServers) Scopes(ctx context.Context) ([]integrations.Scope, error) {
	return s.UoW.Read().Projects().Scopes(ctx)
}

// Picker is the picker of an environment of the project ("" = the template): the servers it may tick, and the lines of those given by a rule of their own.
func (s *ToolServers) Picker(ctx context.Context, project string) (integrations.ToolPicker, error) {
	return s.UoW.Read().ToolServers().Choices(ctx, project)
}

// CredentialChoices is what the sign-in pickers of the page offer: every tool credential that is not Paranoia's own, of every scope (the page groups them; Save holds the one
// picked to the server's scope).
func (s *ToolServers) CredentialChoices(ctx context.Context) ([]integrations.Credential, error) {
	return s.UoW.Read().Credentials().List(ctx, integrations.CredentialFilter{Classes: []integrations.CredentialClass{integrations.ClassTool, integrations.ClassBroker}})
}

// Pickable holds an environment's ticks to the picker at save (a crafted form gets no more than the page offers): every id is offered to the project, or the environment
// lists it already (what is in force is never taken away by a save; the page shows it).
func (s *ToolServers) Pickable(ctx context.Context, project string, ids, held []int64) error {
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	byID := map[int64]integrations.ToolServer{}
	for _, x := range all {
		byID[x.ID] = x
	}
	for _, id := range ids {
		x, ok := byID[id]
		switch {
		case !ok:
			return contract.Refuse(422, "There is no MCP server with id %d. Pick from the list.", id)
		case slices.Contains(held, id), integrations.OfferedTo(x, project):
		case x.OwnerAgent != "":
			return contract.Refuse(422, "%s is the %s's own tool server: it is given to that agent, never through an environment.", x.Name, x.OwnerAgent)
		case x.Fixed():
			return contract.Refuse(422, "%s is given to every run already; an environment does not list it.", x.Name)
		default:
			return contract.Refuse(422, "%s is project %s's own tool server; only that project's environment can list it.", x.Name, x.Scope.Project)
		}
	}
	return nil
}

// SlotServer is the server a slot of the project may be answered with, by name: one the picker offers the project (not given by a rule of its own, not another project's) whose
// credentials the project may have; the server the slot holds already (held, its id) is always fine. It is the one rule of the Environment form's save and of Remove's replacement.
func (s *ToolServers) SlotServer(ctx context.Context, project, name string, held int64) (integrations.ToolServer, error) {
	return slotServer(ctx, s.UoW.Read(), project, name, held)
}

func slotServer(ctx context.Context, r integrations.Repos, project, name string, held int64) (integrations.ToolServer, error) {
	x, err := r.ToolServers().Get(ctx, name)
	if err != nil {
		return x, contract.Refuse(404, "There is no tool server named %q. Pick one from the list.", name)
	}
	if held == x.ID {
		return x, nil
	}
	p, err := r.ToolServers().Choices(ctx, project)
	if err != nil {
		return x, err
	}
	switch {
	case p.Offers(x.ID):
	case x.Fixed():
		return x, contract.Refuse(422, "%s is given by a rule of its own (every run, or one agent's own), not through a slot.", name)
	default:
		return x, contract.Refuse(422, "%s is project %s's own tool server; only that project can answer a slot with it.", name, x.Scope.Project)
	}
	for _, cred := range []string{x.Auth.Cred, x.Auth.User} {
		if cred == "" {
			continue
		}
		cr, err := r.Credentials().Get(ctx, cred)
		if err != nil {
			return x, err
		}
		if err := integrations.CredentialAllowed(cr, project, false); err != nil {
			return x, contract.Refuse(422, "%s cannot answer a slot of %s: %v", name, project, err)
		}
	}
	return x, nil
}

// Save adds (isNew) or edits a server as the page says it: the server's rule (Validate), its address held to the never list, each credential its sign-in names offered to
// the server's scope (a tool credential, global or of the server's own project; one it holds already only to the project rule), and no project but the server's own using it
// when it is one project's. The write and its history row are one unit of work.
func (s *ToolServers) Save(ctx context.Context, by int64, ts integrations.ToolServer, isNew bool) error {
	return s.save(ctx, by, ts, isNew, false)
}

// SaveWithCommands is Save where ts.Commands is the choice of allowed commands (none = any command). It is the owner's alone: the SSH server's page, and the copy of a listed server
// when its sign-in is kept for a project. The deputy-owner's tools hold ToolServersAPI, which does not have it.
func (s *ToolServers) SaveWithCommands(ctx context.Context, by int64, ts integrations.ToolServer, isNew bool) error {
	return s.save(ctx, by, ts, isNew, true)
}

func (s *ToolServers) save(ctx context.Context, by int64, ts integrations.ToolServer, isNew, setCommands bool) error {
	ts, err := s.prepare(ctx, ts)
	if err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		_, err := s.write(ctx, r, by, ts, isNew, setCommands)
		return err
	})
}

// prepare is what a save holds the server to before the unit of work opens: its words trimmed, its scope read, its own rule (Validate) and its address held to the never list.
func (s *ToolServers) prepare(ctx context.Context, ts integrations.ToolServer) (integrations.ToolServer, error) {
	ts.Name, ts.URL = strings.TrimSpace(ts.Name), strings.TrimSpace(ts.URL)
	if ts.Scope.Project != "" {
		sc, err := s.UoW.Read().Projects().Scope(ctx, ts.Scope.Project)
		if err != nil {
			return ts, err
		}
		ts.Scope = sc
	}
	if err := ts.Validate(); err != nil {
		return ts, err
	}
	if ts.Transport == integrations.TransportHTTP {
		if err := s.neverHost(ctx, ts); err != nil {
			return ts, err
		}
	}
	return ts, nil
}

// write is Save's unit of work: the server's rules that need the rows, the row, and the history row, in the caller's unit. It returns the server's id. A target's Add and Save write the
// server and the target in one unit through it.
func (s *ToolServers) write(ctx context.Context, r integrations.Repos, by int64, ts integrations.ToolServer, isNew, setCommands bool) (int64, error) {
	have, err := r.ToolServers().Get(ctx, ts.Name)
	exists := err == nil
	if err != nil && Code(err) != 404 {
		return 0, err
	}
	switch {
	case isNew && exists:
		return 0, contract.Refuse(422, "A tool server named %s exists already; open it in the list to change it.", ts.Name)
	case !isNew && !exists:
		return 0, err
	}
	if exists {
		ts.OwnerAgent = have.OwnerAgent
		if have.OwnerAgent != "" && !ts.Scope.Global() {
			return 0, contract.Refuse(422, "%s is the %s's own tool server, given to that agent in every project; its scope stays All projects.", ts.Name, have.OwnerAgent)
		}
	}
	if ts.Auth.Kind == integrations.SignInTemplate { // a per-project-and-agent template is the seed's (memory): the page keeps it as it is
		if !exists || have.Auth.Kind != integrations.SignInTemplate {
			return 0, contract.Refuse(422, "A credential per project and agent (a template) is set by the seed or `ao mcp add`, not here; pick Token or User and password.")
		}
		ts.Auth = have.Auth
	}
	if !setCommands { // the list is changed on the server's page alone (SaveWithCommands); a caller may hand back the one it read
		if ts.Commands != nil && !slices.Equal(ts.Commands, have.Commands) {
			return 0, contract.Refuse(403, "Only the owner changes a list of allowed commands, on the server's page (%s).", ToolServerHref(ts.Name))
		}
		if ts.Builtin() {
			ts.Commands = have.Commands
		} else {
			ts.Commands = nil
		}
	}
	if err := s.holdCredentials(ctx, r, ts, have, exists); err != nil {
		return 0, err
	}
	if !ts.Scope.Global() {
		for _, u := range have.UsedBy {
			if u.Project != ts.Scope.Project && u.ProjectRuns() {
				return 0, contract.Refuse(422, "%s is used by %s; it cannot be only %s's while another project uses it. Take it out there first.", ts.Name, useWords(u), ts.Scope.Project)
			}
		}
	}
	id, _, err := r.ToolServers().Save(ctx, integrations.ToolServerSave{Server: ts, By: by, Person: true, SetCommands: setCommands})
	if err != nil {
		return 0, err
	}
	action, verb := "toolserver.saved", "saved"
	if !exists {
		action, verb = "toolserver.added", "added"
	}
	after, _ := json.Marshal(map[string]any{"name": ts.Name, "transport": ts.Transport, "address": ts.Address(), "scope": ts.ScopeWords(), "sign_in": ts.SignInWords(), "tools": ts.Tools,
		"all_runs": ts.AllRuns, "keeps": ts.Keeps, "note": ts.Note, "commands": commandWords(ts)})
	var before json.RawMessage
	if exists {
		before, _ = json.Marshal(map[string]any{"name": have.Name, "transport": have.Transport, "address": have.Address(), "scope": have.ScopeWords(), "sign_in": have.SignInWords(),
			"tools": have.Tools, "all_runs": have.AllRuns, "keeps": have.Keeps, "note": have.Note, "commands": commandWords(have)})
	}
	return id, r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: action, ProjectID: projectID(ts.Scope), Link: ToolServerHref(ts.Name), Before: before, After: after,
		Summary: fmt.Sprintf("tool server %s %s: %s, %s, %s, sign-in %s", ts.Name, verb, strings.ToLower(ts.KindWords()), ts.Address(), strings.ToLower(ts.ScopeWords()), ts.SignInWords())})
}

// ToolServerHref is the page of one server.
func ToolServerHref(name string) string { return "/integrations/tools/" + url.PathEscape(name) }

func (s *ToolServers) neverHost(ctx context.Context, ts integrations.ToolServer) error {
	if ts.Builtin() { // the broker's own server has no address; the hosts it is asked to reach are held to the never list at each call (pkg/broker sshserver.go)
		return nil
	}
	if s.Never == nil {
		return contract.Refuse(503, "The never list cannot be read on this instance, so no HTTP tool server can be saved.")
	}
	u, err := url.Parse(ts.URL)
	if err != nil {
		return contract.Refuse(422, "The address of %s cannot be read.", ts.Name)
	}
	hit, bad, err := s.Never.NeverHit(ctx, u.Hostname())
	if err != nil {
		return contract.Refuse(503, "The never list cannot be read (%s), so no HTTP tool server can be saved.", err.Error())
	}
	if bad {
		return contract.Refuse(422, "The tool server %s is at %s, which the never list names (%s): no run may reach it.", ts.Name, u.Hostname(), hit)
	}
	return nil
}

// holdCredentials is the credential rule of a save. A credential picked now must be offered to the server's scope (a tool credential, global or of that project: design M3
// §3.5); one the server already holds is held to the project rule only (the seeded deputy_tools keeps its managed token). Every project that uses the server (its environment
// or its slot) must be allowed each credential too: what a run of that project is given is the server's credential.
func (s *ToolServers) holdCredentials(ctx context.Context, r integrations.Repos, ts, have integrations.ToolServer, exists bool) error {
	held := map[string]bool{}
	if exists {
		for _, n := range have.Auth.Credentials() {
			held[n] = true
		}
	}
	for _, name := range ts.Auth.Credentials() {
		c, err := r.Credentials().Get(ctx, name)
		if Code(err) == 404 {
			return contract.Refuse(422, "There is no credential named %q (see Integrations, Credentials).", name)
		} else if err != nil {
			return err
		}
		switch broker := c.Class == integrations.ClassBroker; {
		case ts.Auth.BrokerSignIn() && !broker:
			return contract.Refuse(422, "%s is not a Broker login. An OAuth refresh token or an SSH key is a credential of class Broker login (Integrations, Credentials), so its secrets are used by the broker alone.", integrations.CredentialWords(name))
		case !ts.Auth.BrokerSignIn() && broker:
			return contract.Refuse(422, "%s is a Broker login, which only an OAuth refresh-token or an SSH sign-in may use; a token or a password is a Tool credential.", integrations.CredentialWords(name))
		}
		if held[name] {
			err = integrations.CredentialAllowed(c, ts.Scope.Project, false)
		} else {
			err = integrations.Offered(c, integrations.For{Use: integrations.UseToolServer, Project: ts.Scope.Project})
		}
		if err != nil {
			return contract.Refuse(422, "%s", err.Error())
		}
		for _, u := range have.UsedBy {
			if u.Project != "" && u.Project != ts.Scope.Project && u.ProjectRuns() {
				if err := integrations.CredentialAllowed(c, u.Project, false); err != nil {
					return contract.Refuse(422, "%s (%s uses this server)", err.Error(), useWords(u))
				}
			}
		}
	}
	return nil
}

// Checked is the outcome of a check in words.
type Checked struct {
	Check integrations.Check
	Tools []string // the names an HTTP server offered (each now recorded, to be classed on its page)
}

// Check is the owner's check of a server. HTTP: the broker's one tools/list with the credential a run of the server's project would present, recorded as the server's last
// check. Started inside the run: which environments' images carry the program (a live check needs a run's container: "What this run gets", M4).
func (s *ToolServers) Check(ctx context.Context, name string) (Checked, error) {
	ts, err := s.Get(ctx, name)
	if err != nil {
		return Checked{}, err
	}
	if ts.Transport == integrations.TransportStdio {
		cs, err := s.UoW.Read().ToolServers().Carriers(ctx, ts.Name)
		if err != nil {
			return Checked{}, err
		}
		var yes, no []string
		for _, c := range cs {
			n := c.Project
			if n == "" {
				n = c.Env
			}
			if c.Carries {
				yes = append(yes, n)
			} else {
				no = append(no, n)
			}
		}
		w := ts.Name + " is started inside each run that lists it; the image must carry the program. "
		if len(yes) > 0 {
			w += "Carried by the images of: " + strings.Join(yes, ", ") + ". "
		} else {
			w += "No environment's image carries it yet. "
		}
		if len(no) > 0 {
			w += "Not by: " + strings.Join(no, ", ") + "."
		}
		c := integrations.Check{At: s.now().UTC(), OK: len(yes) > 0, Text: strings.TrimSpace(w)}
		if !c.OK {
			c.Class = integrations.ClassPlain
		}
		return Checked{Check: c}, s.recordCheck(ctx, ts.Name, c)
	}
	if s.Checker == nil {
		return Checked{}, contract.Refuse(503, "No broker is connected to this instance, so %s cannot be checked.", ts.Name)
	}
	tools, class, problem, err := s.Checker.CheckServer(ctx, ts.Name, ts.Scope.Project)
	at := integrations.Check{At: s.now().UTC()}
	var c Checked
	switch {
	case err != nil: // the broker did not answer: nothing was checked, and that is this press's outcome, recorded with its time (never the old result shown as this one's)
		c.Check = integrations.Failed(integrations.KindToolServer, ts.Name, integrations.ClassInternal, err.Error(), at)
	case problem != "":
		cls := integrations.ParseClass(class)
		if class == string(integrations.ClassPlain) { // the broker's own words (a server with a credential per project and agent)
			cls = integrations.ClassPlain
		}
		c.Check = integrations.Failed(integrations.KindToolServer, ts.Name, cls, problem, at)
	default:
		at.OK, at.Text = true, fmt.Sprintf("%s offers %d tools (%s). Class them below.", ts.Name, len(tools), strings.Join(tools, ", "))
		c.Check, c.Tools = at, tools
	}
	return c, s.recordCheck(ctx, ts.Name, c.Check)
}

func (s *ToolServers) recordCheck(ctx context.Context, name string, c integrations.Check) error {
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.ToolServers().RecordCheck(ctx, name, c)
	})
}

// plan is the removal of a server: who holds it (the current version of an environment that lists it, a project's slot that names it) and the runs that are going with it.
func (s *ToolServers) plan(name string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		ts, err := r.ToolServers().Get(ctx, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		return integrations.Classify(integrations.ObjToolServer, ts.Name, ts.UsedBy), target{kind: integrations.ObjToolServer, name: ts.Name, ids: []int64{ts.ID}}, nil
	}
}

// Removal is what the Remove dialog shows for the server: its holders, each with its page, and the servers a slot may move to.
func (s *ToolServers) Removal(ctx context.Context, name string) (Plan, error) {
	return plan(ctx, s.UoW, s.plan(name))
}

// Remove releases what holds the server (a new version of each environment that lists it) and takes it away, as the deputy-owner does: no replacement is picked, so a project's slot
// that names it refuses, in words. See RemoveWith.
func (s *ToolServers) Remove(ctx context.Context, by int64, name string) error {
	return s.RemoveWith(ctx, by, name, nil)
}

// RemoveWith is Remove with the replacements the owner picked (a slot's new server). It is refused while a run that is going has the server; nothing is written then. A server the
// seed wrote is removed too: its row stays as a tombstone, and the seed does not write it again. Its tools' classes stay with the tombstone; one history row says what was released.
func (s *ToolServers) RemoveWith(ctx context.Context, by int64, name string, rep integrations.Replacements) error {
	return remove(ctx, s.UoW, nil, by, rep, s.plan(name), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		ts, err := r.ToolServers().Get(ctx, name)
		if err != nil {
			return err
		}
		if err := r.ToolServers().Drop(ctx, ts.ID); err != nil {
			return err
		}
		before, _ := json.Marshal(map[string]any{"name": ts.Name, "transport": ts.Transport, "address": ts.Address(), "scope": ts.ScopeWords(), "sign_in": ts.SignInWords(), "commands": commandWords(ts)})
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "toolserver.removed", ProjectID: projectID(ts.Scope), Link: "/integrations/tools", Before: before,
			Summary: fmt.Sprintf("tool server %s removed (%s, %s; %s)", ts.Name, ts.Address(), strings.ToLower(ts.ScopeWords()), releasedWords(rem))})
	})
}

// commandWords is the list as a history entry holds it.
func commandWords(ts integrations.ToolServer) any {
	switch {
	case !ts.Builtin():
		return nil
	case len(ts.Commands) == 0:
		return "any command"
	}
	return ts.Commands
}
