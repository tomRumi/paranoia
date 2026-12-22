// Package memfake is an in-memory settings.UnitOfWork for the service's tests. It follows the Postgres store's rules (a write outside a unit fails with integrations.ErrReadOnly, a
// Do inside a Do is integrations.ErrNestedUnit, a unit that fails changes nothing, an unknown user is a 404 refusal). Test code only: cmd/ao must not import it.
package memfake

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/settings"
)

type state struct {
	rows    map[string][]byte
	by      map[string]int64
	topics  map[int64]string
	code    []string
	keyed   []string
	history []integrations.HistoryEntry
}

func (s state) clone() state {
	s.rows, s.by, s.topics = maps.Clone(s.rows), maps.Clone(s.by), maps.Clone(s.topics)
	s.code, s.keyed = slices.Clone(s.code), slices.Clone(s.keyed)
	s.history = slices.Clone(s.history)
	return s
}

// Store holds the state. Its zero value is not usable; call New.
type Store struct {
	do, mu sync.Mutex
	st     state
}

// New is an empty store.
func New() *Store {
	return &Store{st: state{rows: map[string][]byte{}, by: map[string]int64{}, topics: map[int64]string{}}}
}

// Set puts a row as the seed does (raw JSON).
func (s *Store) Set(name, raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.rows[name] = []byte(raw)
}

// AddCodeProject adds a project that holds a repository.
func (s *Store) AddCodeProject(slug string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.code = append(s.st.code, slug)
	slices.Sort(s.st.code)
}

// AddUser adds a user with a topic.
func (s *Store) AddUser(id int64, topic string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.topics[id] = topic
}

// Row is a committed row's JSON, "" for none.
func (s *Store) Row(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.st.rows[name])
}

// UpdatedBy is who last put the row.
func (s *Store) UpdatedBy(name string) int64 { s.mu.Lock(); defer s.mu.Unlock(); return s.st.by[name] }

// Topic is the user's committed topic.
func (s *Store) Topic(id int64) string { s.mu.Lock(); defer s.mu.Unlock(); return s.st.topics[id] }

// History is the rows the service recorded, oldest first.
func (s *Store) History() []integrations.HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.history)
}

// Do runs fn on a copy and keeps it only when fn returns nil.
func (s *Store) Do(ctx context.Context, fn func(context.Context, settings.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	s.do.Lock()
	defer s.do.Unlock()
	s.mu.Lock()
	work := &view{s: s, st: s.st.clone()}
	s.mu.Unlock()
	if err := fn(ctx, work); err != nil {
		return err
	}
	s.mu.Lock()
	s.st = work.st
	s.mu.Unlock()
	return nil
}

// Read is the committed state; its writes fail with integrations.ErrReadOnly.
func (s *Store) Read() settings.Repos {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &view{s: s, st: s.st.clone(), ro: true}
}

type view struct {
	s  *Store
	st state
	ro bool
}

func (v *view) Settings() settings.Repo          { return (*rows)(v) }
func (v *view) Users() settings.UserRepo         { return (*users)(v) }
func (v *view) Projects() settings.ProjectRepo   { return (*projects)(v) }
func (v *view) Providers() settings.ProviderRepo { return (*providers)(v) }

type projects view

func (p *projects) WithRepo(context.Context) ([]string, error) { return slices.Clone(p.st.code), nil }
func (v *view) History() integrations.HistoryRepo              { return (*hist)(v) }

type rows view

func (r *rows) Lookup(_ context.Context, name string) ([]byte, bool, error) {
	b, ok := r.st.rows[name]
	return slices.Clone(b), ok, nil
}
func (r *rows) Lock(ctx context.Context, name string) ([]byte, bool, error) {
	if r.ro {
		return nil, false, integrations.ErrReadOnly
	}
	return r.Lookup(ctx, name)
}
func (r *rows) Put(_ context.Context, name string, raw []byte, by int64) error {
	if r.ro {
		return integrations.ErrReadOnly
	}
	if !json.Valid(raw) { // the store's value is jsonb: Postgres refuses bytes that are not JSON
		return fmt.Errorf("memfake: setting %s: invalid input syntax for type json", name)
	}
	r.st.rows[name], r.st.by[name] = slices.Clone(raw), by
	return nil
}
func (r *rows) Delete(_ context.Context, name string) error {
	if r.ro {
		return integrations.ErrReadOnly
	}
	delete(r.st.rows, name)
	return nil
}

type users view

func (u *users) NtfyTopic(_ context.Context, id int64) (string, error) {
	t, ok := u.st.topics[id]
	if !ok {
		return "", contract.Refuse(404, "no such user")
	}
	return t, nil
}
func (u *users) SetNtfyTopic(_ context.Context, id int64, topic string) error {
	if u.ro {
		return integrations.ErrReadOnly
	}
	u.st.topics[id] = topic
	return nil
}

type hist view

func (h *hist) Record(_ context.Context, e integrations.HistoryEntry) error {
	if h.ro {
		return integrations.ErrReadOnly
	}
	if err := e.Validate(); err != nil {
		return err
	}
	h.st.history = append(h.st.history, e)
	return nil
}
func (h *hist) Recent(_ context.Context, n int) ([]integrations.HistoryEntry, error) {
	out := slices.Clone(h.st.history)
	slices.Reverse(out)
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// AddBearerProvider adds a live provider with a bearer key.
func (s *Store) AddBearerProvider(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.keyed = append(s.st.keyed, name)
	slices.Sort(s.st.keyed)
}

type providers view

func (p *providers) BearerKeyed(context.Context) ([]string, error) {
	return slices.Clone(p.st.keyed), nil
}
