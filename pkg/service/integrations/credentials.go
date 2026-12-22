package integrations

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// Vault is what the Credentials service asks of the broker (pkg/broker CredentialVault): it writes and destroys by a secret_refs name and reads versions, never a value. Its
// refusals are already in fixed words (contract.Refusal); nothing it says echoes a value.
type Vault interface {
	Write(ctx context.Context, name, value string, by int64) error
	Destroy(ctx context.Context, name string, by int64) error
	// Meta is the vault's word on every secret name: its entry's version and time, the last use.
	Meta(ctx context.Context) (map[string]integrations.ValueMeta, error)
}

// ValueMax bounds one value (the broker's own bound is 1 MiB of JSON, pkg/broker admin.go writeSecret).
const ValueMax = 1 << 20

// Credentials is the service behind Resources → Credentials and every credential picker (design M3 §3.3). A value goes only to the broker: never into a row, a history
// entry, an error or a log.
type Credentials struct {
	UoW         integrations.UnitOfWork
	Vault       Vault  // nil: no broker on this instance; lists still work, every write is refused in words
	GlobalMount string // the vault mount of shared credentials (AO_BAO_MOUNT)
}

// Entry is one vault entry as the page shows it: its rows (one per field), the vault's version, and every use of any of its rows.
type Entry struct {
	Path          string // mount/path
	Name          string // the label: the name the owner gave it
	Scope         integrations.Scope
	Class         integrations.CredentialClass
	ConnectorOnly bool
	Rows          []integrations.Credential
	Value         integrations.ValueMeta // the entry's version (the vault versions the entry, not a field)
	UsedBy        []integrations.Use
}

// Listing is a list with the vault's word on it: VaultWords is why versions are missing, in words ("" = they are not).
type Listing struct {
	Entries    []Entry
	Managed    int // managed rows the filter would add with IncludeManaged
	Scopes     []integrations.Scope
	VaultWords string
}

// List is the entries the filter lets through, with their uses and the vault's versions. Values are never read.
func (s *Credentials) List(ctx context.Context, f integrations.CredentialFilter) (Listing, error) {
	r := s.UoW.Read()
	rows, err := r.Credentials().List(ctx, f)
	if err != nil {
		return Listing{}, err
	}
	var l Listing
	if !f.IncludeManaged {
		mf := f
		mf.Classes, mf.IncludeManaged = []integrations.CredentialClass{integrations.ClassManaged}, false
		managed, err := r.Credentials().List(ctx, mf)
		if err != nil {
			return Listing{}, err
		}
		l.Managed = len(managed)
	}
	if l.Scopes, err = r.Projects().Scopes(ctx); err != nil {
		return Listing{}, err
	}
	uses, err := r.Credentials().UsedBy(ctx, rows)
	if err != nil {
		return Listing{}, err
	}
	var meta map[string]integrations.ValueMeta
	switch {
	case s.Vault == nil:
		l.VaultWords = "No broker is connected to this instance, so the vault's versions cannot be shown and no value can be written."
	default:
		if meta, err = s.Vault.Meta(ctx); err != nil {
			l.VaultWords = "The vault's versions cannot be read now: the broker did not answer."
		}
	}
	for i := range rows {
		rows[i].UsedBy = uses[rows[i].ID]
		rows[i].Value = meta[rows[i].Name]
	}
	l.Entries = Group(rows)
	return l, nil
}

// Group puts rows of one vault entry together, in the order of the rows.
func Group(rows []integrations.Credential) []Entry {
	var out []Entry
	at := map[string]int{}
	for _, c := range rows {
		p := c.Vault.FullPath()
		i, ok := at[p]
		if !ok {
			i = len(out)
			at[p] = i
			out = append(out, Entry{Path: p, Name: c.DisplayName(), Scope: c.Scope, Class: c.Class})
		}
		e := &out[i]
		e.Rows = append(e.Rows, c)
		e.ConnectorOnly = e.ConnectorOnly || c.ConnectorOnly
		if c.Value.Version > e.Value.Version || (c.Value.Version == e.Value.Version && c.Value.UpdatedAt.After(e.Value.UpdatedAt)) {
			lu, lb := e.Value.LastUsedAt, e.Value.LastUsedBy
			e.Value = c.Value
			e.Value.LastUsedAt, e.Value.LastUsedBy = lu, lb
		}
		if c.Value.LastUsedAt.After(e.Value.LastUsedAt) {
			e.Value.LastUsedAt, e.Value.LastUsedBy = c.Value.LastUsedAt, c.Value.LastUsedBy
		}
		for _, u := range c.UsedBy {
			if !slices.Contains(e.UsedBy, u) {
				e.UsedBy = append(e.UsedBy, u)
			}
		}
	}
	return out
}

// Choices is the one picker query (design M3 §3.5): the credentials a use of that kind in that project may pick, so a picker never lists another project's or a managed one,
// nor one of another class.
func (s *Credentials) Choices(ctx context.Context, f integrations.For) ([]integrations.Credential, error) {
	rows, err := s.UoW.Read().Credentials().List(ctx, integrations.CredentialFilter{Classes: []integrations.CredentialClass{integrations.ClassFor(f.Use)}})
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, c := range rows {
		if integrations.Offered(c, f) == nil {
			out = append(out, c)
		}
	}
	return out, nil
}

// Allowed holds a picked credential (by its row id) to the picker's rule again at save: a crafted form gets no more than the page offers. The refusal is in words (422).
func (s *Credentials) Allowed(ctx context.Context, id int64, f integrations.For) (integrations.Credential, error) {
	c, err := s.UoW.Read().Credentials().ByID(ctx, id)
	if err != nil {
		return c, err
	}
	if err := integrations.Offered(c, f); err != nil {
		return c, contract.Refuse(422, "%s", err.Error())
	}
	return c, nil
}

// AllowedByName is Allowed for a place that names a credential by its row's name (an MCP server's fixed secret, a connector's ENV=name line).
func (s *Credentials) AllowedByName(ctx context.Context, name string, f integrations.For) (integrations.Credential, error) {
	c, err := s.UoW.Read().Credentials().Get(ctx, name)
	if err != nil {
		return c, err
	}
	if err := integrations.Offered(c, f); err != nil {
		return c, contract.Refuse(422, "%s", err.Error())
	}
	return c, nil
}

// FitsUse holds a named credential to the one-class rule only (never managed, the use's own class), for a place whose project rule is checked elsewhere (an MCP server not yet
// slotted belongs to no project: the broker checks the project when a slot is filled, R2-3). A missing name is a 404 refusal.
func (s *Credentials) FitsUse(ctx context.Context, name string, use integrations.UseKind) error {
	c, err := s.UoW.Read().Credentials().Get(ctx, name)
	if err != nil {
		return err
	}
	if err := integrations.Offered(c, integrations.For{Use: use, Project: integrations.ProjectOfVault(c.Vault)}); err != nil {
		return contract.Refuse(422, "%s", err.Error())
	}
	return nil
}

func useWords(u integrations.Use) string {
	switch u.Kind {
	case integrations.UseProvider:
		return "model provider " + u.Name
	case integrations.UseToolServer:
		return "tool server " + u.Name
	case integrations.UseConnector:
		return "the connector of project " + u.Name
	case integrations.UseEnvFile:
		return "environment " + u.Name
	case integrations.UseCodeHost:
		return "code host " + u.Name
	case integrations.UseSkillSource:
		return "skill source " + u.Name
	case integrations.UseEnvironment:
		if u.Project != "" {
			return "the environment of project " + u.Project
		}
		return "the environment " + u.Name
	case integrations.UseSlot:
		return "the slot " + u.Name + " of project " + u.Project
	case integrations.UseTarget:
		return "the target " + u.Name + " of project " + u.Project
	case integrations.UseLiveRun:
		return "the run " + u.Name + " that is going"
	case integrations.UseAgent:
		return "agent " + u.Name
	}
	return string(u.Kind) + " " + u.Name
}

func (s *Credentials) noBroker() error {
	return contract.Refuse(503, "Credentials cannot be written on this instance: no broker is connected.")
}

func checkValue(v string) error {
	if len(v) > ValueMax {
		return contract.Refuse(413, "The value is too big: at most 1 MiB. Nothing was written.")
	}
	return nil
}

// Declare adds a credential's rows (one per field) with one history row in one unit of work, then writes the values given (field → value) through the broker. A value that
// the broker refuses leaves the declaration, with no value for that field; the refusal says so. Values may be empty: the field then waits for its value.
func (s *Credentials) Declare(ctx context.Context, by int64, n integrations.NewCredential, values map[string]string) ([]integrations.Credential, error) {
	return s.declare(ctx, by, n, values, "")
}

func (s *Credentials) declare(ctx context.Context, by int64, n integrations.NewCredential, values map[string]string, from string) ([]integrations.Credential, error) {
	if s.Vault == nil {
		return nil, s.noBroker()
	}
	n.GlobalMount = s.GlobalMount
	if n.Scope.Project != "" {
		sc, err := s.UoW.Read().Projects().Scope(ctx, n.Scope.Project)
		if err != nil {
			return nil, err
		}
		n.Scope = sc
	}
	if err := n.Validate(); err != nil {
		return nil, err
	}
	for f, v := range values {
		if !slices.Contains(n.Fields, f) {
			return nil, contract.Refuse(422, "There is no field %s in this credential.", f)
		}
		if err := checkValue(v); err != nil {
			return nil, err
		}
	}
	where := "shared by every project"
	if !n.Scope.Global() {
		where = "of project " + n.Scope.Project
	}
	summary := fmt.Sprintf("credential %s (%s) declared, %s, class %s, fields %s%s (no value recorded)", n.Name, n.Vault().FullPath(), where, n.Class, strings.Join(n.Fields, ", "),
		map[bool]string{true: ", connector only"}[n.ConnectorOnly])
	if from != "" {
		summary += "; a duplicate of " + from + " for another use (its value was typed again)"
	}
	after, _ := json.Marshal(map[string]any{"name": n.Name, "path": n.Vault().FullPath(), "class": n.Class, "fields": n.Fields, "connector_only": n.ConnectorOnly, "duplicate_of": from})
	var rows []integrations.Credential
	err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		var err error
		if rows, err = r.Credentials().Declare(ctx, by, n.Rows()); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "secret", Action: "credential.declared", Summary: summary, ProjectID: projectID(n.Scope),
			Link: "/integrations/credentials", After: after})
	})
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		v := values[c.Vault.Field]
		if v == "" {
			continue
		}
		if err := s.Vault.Write(ctx, c.Name, v, by); err != nil {
			return rows, contract.Refuse(refusalCode(err), "Credential %s was added, but the value of its field %s was not saved (%s). Set it on its line below.", n.Name, c.Vault.Field, strings.TrimSuffix(err.Error(), "."))
		}
	}
	return rows, nil
}

// Duplicate makes a second credential with a new name and its own value for a use of another class (design M3 §3.1: one value, two uses, two credentials, two names). It has
// the fields and the scope of the first; the app cannot read the first's value, so the owner types it again.
func (s *Credentials) Duplicate(ctx context.Context, by int64, from, name string, class integrations.CredentialClass, values map[string]string) ([]integrations.Credential, error) {
	src, err := s.UoW.Read().Credentials().Get(ctx, from)
	if err != nil {
		return nil, err
	}
	if src.Class == integrations.ClassManaged {
		return nil, contract.Refuse(403, "%s is made and rotated by Paranoia itself; it cannot be duplicated.", from)
	}
	entry, err := s.entryRows(ctx, s.UoW.Read(), src)
	if err != nil {
		return nil, err
	}
	var fields []string
	for _, c := range entry {
		fields = append(fields, c.Vault.Field)
	}
	return s.declare(ctx, by, integrations.NewCredential{Name: name, Scope: src.Scope, Class: class, Fields: fields}, values, src.DisplayName())
}

// Set writes a new version of one field's value (also the rotation: the vault keeps the old version). The broker records the write in the history with its version.
func (s *Credentials) Set(ctx context.Context, by int64, name, value string) error {
	if s.Vault == nil {
		return s.noBroker()
	}
	c, err := s.UoW.Read().Credentials().Get(ctx, name)
	if err != nil {
		return err
	}
	switch {
	case c.Class == integrations.ClassManaged:
		return contract.Refuse(403, "%s is made and rotated by Paranoia itself; its value is not set here.", name)
	case value == "":
		return contract.Refuse(422, "A value is required; nothing was written.")
	}
	if err := checkValue(value); err != nil {
		return err
	}
	return s.Vault.Write(ctx, name, value, by)
}

// plan is the removal of a credential: every use of any of its rows (providers, code hosts, tool servers, skill sources, environments' files, connectors) and the runs that are going
// with an environment version that names it. A managed credential is never removed here.
func (s *Credentials) plan(name string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		c, err := r.Credentials().Get(ctx, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		if c.Class == integrations.ClassManaged {
			return integrations.Removal{}, target{}, contract.Refuse(403, "%s is made and rotated by Paranoia itself; it is not removed here.", name)
		}
		rows, err := s.entryRows(ctx, r, c)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		uses, err := r.Credentials().UsedBy(ctx, rows)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		tgt := target{kind: integrations.ObjCredential, name: c.DisplayName()}
		for _, x := range rows {
			tgt.ids, tgt.names = append(tgt.ids, x.ID), append(tgt.names, x.Name)
		}
		rem := integrations.Classify(integrations.ObjCredential, c.DisplayName(), flatten(uses, rows))
		for i, h := range rem.Holders { // a tool server that names it only as its read-only secret: no field the page edits holds it, so it cannot be moved to another credential here
			if h.Kind != integrations.UseToolServer {
				continue
			}
			if ts, err := r.ToolServers().Get(ctx, h.Name); err == nil && !slices.Contains(tgt.names, ts.Auth.Cred) && !(ts.Auth.Kind == integrations.SignInBasic && slices.Contains(tgt.names, ts.Auth.User)) {
				rem.Holders[i].Needs, rem.Holders[i].Why = "", "it names this credential as its read-only secret, which this page does not change: take it out on the server's own page first"
			}
		}
		return rem, tgt, nil
	}
}

// Removal is what the Remove dialog shows for the credential: each holder with its page, and the credentials that may take its place.
func (s *Credentials) Removal(ctx context.Context, name string) (Plan, error) {
	return plan(ctx, s.UoW, s.plan(name))
}

// Remove takes back the whole vault entry and moves nothing: a holder that needs another credential refuses it, in words (the deputy-owner's way; RemoveWith takes the pick).
func (s *Credentials) Remove(ctx context.Context, by int64, name string) error {
	return s.RemoveWith(ctx, by, name, nil)
}

// RemoveWith takes back the whole vault entry of the named row (design M3 Q3): each holder is released first (an environment's file list without it; a provider, code host, tool
// server or skill source that signs in with it moves to rep[ObjCredential]); refused for a managed one and while a run that is going has it, or a holder that cannot be released
// (a connector configured by hand). Then its rows become tombstones, the vault entry is destroyed through the broker, and one history row says so, all in one unit of work: the rows
// and the history row commit only once the vault entry is gone, and a refused delete keeps everything. Owner only: the page checks the role.
func (s *Credentials) RemoveWith(ctx context.Context, by int64, name string, rep integrations.Replacements) error {
	if s.Vault == nil {
		return s.noBroker()
	}
	return remove(ctx, s.UoW, nil, by, rep, s.plan(name), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		c, err := r.Credentials().Get(ctx, name)
		if err != nil {
			return err
		}
		rows, err := s.entryRows(ctx, r, c)
		if err != nil {
			return err
		}
		if _, err := r.Credentials().RemoveEntry(ctx, c.Vault.FullPath()); err != nil {
			return err
		}
		var fields []string
		for _, x := range rows {
			fields = append(fields, x.Vault.Field)
		}
		before, _ := json.Marshal(map[string]any{"name": c.DisplayName(), "path": c.Vault.FullPath(), "class": c.Class, "fields": fields})
		if err := r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "secret", Action: "credential.removed", ProjectID: projectID(c.Scope), Link: "/integrations/credentials", Before: before,
			Summary: fmt.Sprintf("credential %s removed: its rows (%s) and its vault entry %s with every version (%s)", c.DisplayName(), strings.Join(fields, ", "), c.Vault.FullPath(), releasedWords(rem))}); err != nil {
			return err
		}
		// The vault entry is destroyed before the unit commits: a refused destroy keeps everything; a commit that fails after it leaves the rows with no value (version 0
		// on the page), which a second Remove finishes.
		return s.Vault.Destroy(ctx, c.Name, by)
	})
}

func flatten(uses map[int64][]integrations.Use, rows []integrations.Credential) []integrations.Use {
	var all []integrations.Use
	for _, x := range rows {
		all = append(all, uses[x.ID]...)
	}
	return all
}

// entryRows is every row of c's vault entry.
func (s *Credentials) entryRows(ctx context.Context, r integrations.Repos, c integrations.Credential) ([]integrations.Credential, error) {
	sc := c.Scope
	all, err := r.Credentials().List(ctx, integrations.CredentialFilter{Scope: &sc, IncludeManaged: true})
	if err != nil {
		return nil, err
	}
	var out []integrations.Credential
	for _, x := range all {
		if x.Vault.FullPath() == c.Vault.FullPath() {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b integrations.Credential) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func projectID(s integrations.Scope) *int64 {
	if s.Global() {
		return nil
	}
	id := s.ProjectID
	return &id
}

// Code is the HTTP status of a service error: a refusal's or an in-use refusal's own, else 500 for the database and the like.
func Code(err error) int {
	var cr *integrations.CannotRemove
	var pd *PartlyDone
	var rf contract.Refusal
	switch {
	case errors.As(err, &pd):
		return pd.Code()
	case errors.As(err, &cr):
		return cr.Code()
	case errors.As(err, &rf):
		return rf.Code
	}
	return 500
}

func refusalCode(err error) int {
	if c := Code(err); c != 500 {
		return c
	}
	return 502
}
