// Package memfake is an in-memory schedules.UnitOfWork for the service's tests. It follows the Postgres store's rules (a write outside a unit fails with integrations.ErrReadOnly,
// a Do inside a Do is integrations.ErrNestedUnit, a unit that fails changes nothing, a live name is unique). Test code only: cmd/ao must not import it.
package memfake

import (
	"context"
	"slices"
	"strings"
	"sync"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/schedules"
)

type state struct {
	rows    []schedules.Schedule
	removed map[int64]bool
	next    int64
	history []integrations.HistoryEntry
}

func (s state) clone() state {
	s.rows, s.history = slices.Clone(s.rows), slices.Clone(s.history)
	m := map[int64]bool{}
	for k, v := range s.removed {
		m[k] = v
	}
	s.removed = m
	return s
}

// Store holds the state. Its zero value is not usable; call New.
type Store struct {
	do, mu sync.Mutex
	st     state
}

// New is an empty store.
func New() *Store { return &Store{st: state{removed: map[int64]bool{}}} }

// History is the rows the service recorded, oldest first.
func (s *Store) History() []integrations.HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.st.history)
}

// All is the committed live schedules.
func (s *Store) All() []schedules.Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	return (&view{st: s.st.clone()}).live()
}

// Do runs fn on a copy and keeps it only when fn returns nil.
func (s *Store) Do(ctx context.Context, fn func(context.Context, schedules.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	s.do.Lock()
	defer s.do.Unlock()
	s.mu.Lock()
	work := &view{st: s.st.clone()}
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
func (s *Store) Read() schedules.Repos {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &view{st: s.st.clone(), ro: true}
}

type view struct {
	st state
	ro bool
}

func (v *view) Schedules() schedules.Repo         { return (*repo)(v) }
func (v *view) History() integrations.HistoryRepo { return (*hist)(v) }

type repo view

func (r *repo) live() (out []schedules.Schedule) {
	for _, s := range r.st.rows {
		if !r.st.removed[s.ID] {
			out = append(out, s)
		}
	}
	return out
}

func (v *view) live() []schedules.Schedule { return (*repo)(v).live() }

func (r *repo) List(context.Context) ([]schedules.Schedule, error) { return r.live(), nil }

func (r *repo) find(id int64) int {
	for i, s := range r.st.rows {
		if s.ID == id && !r.st.removed[id] {
			return i
		}
	}
	return -1
}

func (r *repo) Lock(_ context.Context, id int64) (schedules.Schedule, error) {
	if r.ro {
		return schedules.Schedule{}, integrations.ErrReadOnly
	}
	i := r.find(id)
	if i < 0 {
		return schedules.Schedule{}, schedules.ErrNoSchedule
	}
	return r.st.rows[i], nil
}

func (r *repo) taken(name string, except int64) bool {
	for _, s := range r.live() {
		if s.ID != except && strings.EqualFold(s.Name, name) {
			return true
		}
	}
	return false
}

func (r *repo) Add(_ context.Context, s schedules.Schedule) (int64, error) {
	if r.ro {
		return 0, integrations.ErrReadOnly
	}
	if r.taken(s.Name, 0) {
		return 0, schedules.ErrNameTaken(s.Name)
	}
	r.st.next++
	s.ID = r.st.next
	r.st.rows = append(r.st.rows, s)
	return s.ID, nil
}

func (r *repo) Save(_ context.Context, s schedules.Schedule) error {
	if r.ro {
		return integrations.ErrReadOnly
	}
	i := r.find(s.ID)
	if i < 0 {
		return schedules.ErrNoSchedule
	}
	if r.taken(s.Name, s.ID) {
		return schedules.ErrNameTaken(s.Name)
	}
	r.st.rows[i].Name, r.st.rows[i].Prompt, r.st.rows[i].Spec, r.st.rows[i].Enabled, r.st.rows[i].NextRunAt = s.Name, s.Prompt, s.Spec, s.Enabled, s.NextRunAt
	return nil
}

func (r *repo) Remove(_ context.Context, id int64) error {
	if r.ro {
		return integrations.ErrReadOnly
	}
	if r.find(id) < 0 {
		return schedules.ErrNoSchedule
	}
	r.st.removed[id] = true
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

// SetLast writes what a finished run leaves on a schedule (the loop's write, through the queue in production): the status, the note, the run, the chat and the failures in a row.
func (s *Store) SetLast(id int64, status, note string, run, chat int64, streak int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.rows {
		if s.st.rows[i].ID == id {
			s.st.rows[i].LastStatus, s.st.rows[i].LastNote, s.st.rows[i].LastRunID, s.st.rows[i].ChatID, s.st.rows[i].FailStreak = status, note, run, chat, streak
		}
	}
}
