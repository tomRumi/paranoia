package memfake

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// server is a row of ao.mcp_servers as the fake keeps it: the domain value plus who wrote it last (0 = the seed, as written_by NULL).
type server struct {
	integrations.ToolServer
	writtenBy int64
}

// PutServer adds a server row as the seed writes it (written by no person), with what only the seed sets: an agent's own, every run's, a seen tool's class. It returns the row.
func (s *Store) PutServer(ts integrations.ToolServer) integrations.ToolServer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.srvID++
	ts.ID, ts.Seeded, ts.By, ts.UsedBy = s.st.srvID, true, "seed", nil
	if ts.Auth.Kind == "" {
		ts.Auth.Kind = integrations.SignInNone
	}
	ts.Classes = maps.Clone(ts.Classes)
	s.st.servers[ts.ID] = server{ToolServer: ts}
	return ts
}

// PutServerUse records that u holds the server id (an environment's current version lists it, a project's slot names it, a live run has it).
func (s *Store) PutServerUse(id int64, u integrations.Use) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.srvUses[id] = append(slices.Clone(s.st.srvUses[id]), u)
}

// ClearServerUses drops the uses of kind that hold the server id (a run that ended).
func (s *Store) ClearServerUses(id int64, kind integrations.UseKind) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.srvUses[id] = slices.DeleteFunc(slices.Clone(s.st.srvUses[id]), func(u integrations.Use) bool { return u.Kind == kind })
}

// PutEnv sets the tools the image of an environment's current version carries; an environment not there is made (of project, "" = the template) at version 1.
func (s *Store) PutEnv(name, project string, tools []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.st.env(name, project)
	e.cur.Image.Carried = slices.Clone(tools)
	s.st.envs[name] = e
}

type toolServers repos

func (t toolServers) out(st *state, sv server) integrations.ToolServer {
	ts := sv.ToolServer
	ts.Classes = maps.Clone(ts.Classes)
	ts.Tools, ts.Command = slices.Clone(ts.Tools), slices.Clone(ts.Command)
	ts.UsedBy = append(slices.Clone(st.srvUses[ts.ID]), targetUses(st, ts.ID)...)
	slices.SortFunc(ts.UsedBy, func(a, b integrations.Use) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Project, b.Project), cmp.Compare(a.Name, b.Name))
	})
	if ts.Scope.Project != "" { // a project that is gone lets go of its servers (0727's ON DELETE SET NULL)
		if _, ok := st.projects[ts.Scope.Project]; !ok {
			ts.Scope = integrations.Scope{}
		}
	}
	return ts
}

func (t toolServers) List(ctx context.Context) ([]integrations.ToolServer, error) {
	var out []integrations.ToolServer
	repos(t).state(func(st *state) {
		for _, sv := range st.servers {
			out = append(out, t.out(st, sv))
		}
	})
	slices.SortFunc(out, func(a, b integrations.ToolServer) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (t toolServers) Get(ctx context.Context, name string) (integrations.ToolServer, error) {
	name = strings.TrimSpace(name)
	var got integrations.ToolServer
	found := false
	repos(t).state(func(st *state) {
		for _, sv := range st.servers {
			if sv.Name == name {
				got, found = t.out(st, sv), true
			}
		}
	})
	if !found {
		return got, contract.Refuse(404, "There is no tool server named %q.", name)
	}
	return got, nil
}

func (t toolServers) Choices(ctx context.Context, project string) (integrations.ToolPicker, error) {
	all, err := t.List(ctx)
	if err != nil {
		return integrations.ToolPicker{}, err
	}
	return integrations.PickerOf(all, project), nil
}

func (t toolServers) Carriers(ctx context.Context, name string) ([]integrations.Carrier, error) {
	var out []integrations.Carrier
	repos(t).state(func(st *state) {
		for env, e := range st.envs {
			out = append(out, integrations.Carrier{Env: env, Project: e.cur.Project, Carries: slices.Contains(e.cur.Image.Carried, name)})
		}
	})
	slices.SortFunc(out, func(a, b integrations.Carrier) int {
		// the template first, then by project (the store's order: kind template before project, then by slug)
		return cmp.Or(cmp.Compare(boolInt(a.Project != ""), boolInt(b.Project != "")), cmp.Compare(cmp.Or(a.Project, a.Env), cmp.Or(b.Project, b.Env)))
	})
	return out, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (t toolServers) RecordCheck(ctx context.Context, name string, c integrations.Check) error {
	st, err := repos(t).writer()
	if err != nil {
		return err
	}
	for id, sv := range st.servers {
		if sv.Name == name {
			sv.LastCheck = c
			st.servers[id] = sv
		}
	}
	return nil
}

func (t toolServers) Drop(ctx context.Context, id int64) error {
	st, err := repos(t).writer()
	if err != nil {
		return err
	}
	delete(st.servers, id)
	delete(st.srvUses, id)
	return nil
}

// credByName is the id and the project folder of a credential row, or the store's refusal.
func credByName(st *state, name string) (int64, string, error) {
	for id, c := range st.creds {
		if !st.gone[id] && c.Name == name {
			return c.ID, integrations.ProjectOfVault(c.Vault), nil
		}
	}
	return 0, "", contract.Refuse(422, "There is no credential named %q (see Integrations, Credentials).", name)
}

func (t toolServers) Save(ctx context.Context, w integrations.ToolServerSave) (int64, bool, error) {
	st, err := repos(t).writer()
	if err != nil {
		return 0, false, err
	}
	s := w.Server
	s.Name, s.URL = strings.TrimSpace(s.Name), strings.TrimSpace(s.URL)
	w.Server = s
	if err := w.Validate(); err != nil {
		return 0, false, err
	}
	if w.SetCommands && len(s.Commands) > 0 {
		if !s.Builtin() {
			return 0, false, contract.Refuse(422, "A list of allowed commands is for an SSH server alone.")
		}
		if err := integrations.CheckCommandList(s.Commands); err != nil {
			return 0, false, err
		}
	}
	if !st.actors[w.By] {
		return 0, false, fmt.Errorf("actor %d does not exist", w.By)
	}
	credProject, err := credsProject(st, s)
	if err != nil {
		return 0, false, err
	}
	var have *server
	for id := range st.servers {
		if sv := st.servers[id]; sv.Name == s.Name {
			have = &sv
		}
	}
	if have != nil && (have.Transport != s.Transport || !(w.Person || have.writtenBy == 0 || have.writtenBy == st.system || have.writtenBy == w.By)) {
		if !w.Person {
			return 0, false, nil
		}
		if have.Transport == integrations.TransportStdio {
			return 0, false, contract.Refuse(409, "The server %q is started inside the run (stdio); it has no address. A server's kind does not change: add the HTTP server under another name.", s.Name)
		}
		return 0, false, contract.Refuse(409, "The server %q is an HTTP server; a server's kind does not change: add the one started inside the run under another name.", s.Name)
	}
	if have != nil && have.Commands != nil && !w.SetCommands && s.Transport == integrations.TransportHTTP && !s.Builtin() {
		if !w.Person {
			return 0, false, nil
		}
		return 0, false, contract.Refuse(409, "The server %q is an SSH server that runs only a list of allowed commands; it does not become another kind of server by this save. Choose \"Any command\" on its page under Tool servers first.", s.Name)
	}
	row := st.merged(w, have, credProject)
	classTools(&row, w)
	st.servers[row.ID] = row
	return row.ID, true, nil
}

// credsProject is the project folder of the credentials an HTTP server's sign-in names (the store's refusal for one that is not there).
func credsProject(st *state, s integrations.ToolServer) (string, error) {
	project := ""
	if s.Transport == integrations.TransportHTTP && slices.Contains([]string{integrations.SignInToken, integrations.SignInBasic, integrations.SignInOAuthRefresh, integrations.SignInSSHKey}, s.Auth.Kind) {
		for _, n := range s.Auth.Credentials() {
			_, p, err := credByName(st, n)
			if err != nil {
				return "", err
			}
			if project == "" {
				project = p
			}
		}
	}
	return project, nil
}

// merged is the row the write leaves: what it says, over what the row had of what it does not say (the store's columns kept by coalesce and CASE).
func (st *state) merged(w integrations.ToolServerSave, have *server, credProject string) server {
	s := w.Server
	row := server{ToolServer: s, writtenBy: w.By}
	row.UsedBy, row.Seeded, row.By, row.LastCheck = nil, false, fmt.Sprint(w.By), integrations.Check{}
	row.Tools, row.Command = slices.Clone(s.Tools), slices.Clone(s.Command)
	row.Commands = nil
	if w.SetCommands && len(s.Commands) > 0 {
		row.Commands = slices.Clone(s.Commands)
	} else if !w.SetCommands && have != nil {
		row.Commands = slices.Clone(have.Commands)
	}
	if s.Transport == integrations.TransportStdio {
		row.Auth, row.AllRuns = integrations.ToolAuth{Kind: integrations.SignInNone}, false
	}
	if row.Auth.Kind == "" {
		row.Auth.Kind = integrations.SignInNone
	}
	if have != nil {
		row.ID, row.OwnerAgent, row.LastCheck, row.Classes = have.ID, have.OwnerAgent, have.LastCheck, maps.Clone(have.Classes)
		if w.KeepScope {
			row.Scope = have.Scope
		}
		if w.KeepScheme && s.Transport == integrations.TransportHTTP { // the row keeps its scheme and basic user name
			switch {
			case row.Auth.Kind == integrations.SignInToken && have.Auth.Kind == integrations.SignInBasic:
				row.Auth.Kind, row.Auth.User = integrations.SignInBasic, have.Auth.User
			case row.Auth.Kind == integrations.SignInBasic:
				row.Auth.Kind = integrations.SignInBasic
			case row.Auth.Kind == integrations.SignInToken && (have.Auth.Kind == integrations.SignInOAuthRefresh || have.Auth.Kind == integrations.SignInSSHKey):
				row.Auth.Kind = have.Auth.Kind
			}
		}
	} else {
		st.srvID++
		row.ID = st.srvID
		if w.KeepScope && !s.AllRuns && s.OwnerAgent == "" && credProject != "" { // 0727's trigger: a new row's scope is its credential's project
			if sc, ok := st.projects[credProject]; ok {
				row.Scope = sc
			}
		}
	}
	if w.By == st.system { // the seed's actor: the row counts as the seed's, as a row written by no person (written_by NULL)
		row.Seeded, row.By = true, "seed"
	}
	return row
}

// classTools is the store's classTools on the row's map.
func classTools(row *server, w integrations.ToolServerSave) {
	s := w.Server
	if row.Classes == nil {
		row.Classes = map[string]string{}
	}
	if len(s.Tools) > 0 && w.ToolClass != "" {
		for tool, c := range row.Classes {
			if c == "read" && (w.ToolClass != "read" || !slices.Contains(s.Tools, tool)) {
				delete(row.Classes, tool)
			}
		}
		for _, tool := range s.Tools {
			row.Classes[tool] = w.ToolClass
		}
	}
	for tool, c := range s.Classes {
		if _, seen := row.Classes[tool]; seen {
			row.Classes[tool] = c
		}
	}
	if len(row.Classes) == 0 {
		row.Classes = nil
	}
}

// SetSystem makes id the seed's actor (the actor named system): what it writes counts as the seed's.
func (s *Store) SetSystem(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.actors[id], s.st.system = true, id
}
