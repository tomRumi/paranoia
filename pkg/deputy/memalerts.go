package deputy

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// MemAlerts is Alerts in memory, with pkg/ops's rules (one open alert per key; Raise on an open key does nothing; after Resolve the next Raise opens a new one). It stands in for
// ops.Store in tests; it keeps nothing across a restart.
type MemAlerts struct {
	mu   sync.Mutex
	list []Alert
}

func (m *MemAlerts) Raise(_ context.Context, _ int64, key, text, cause string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.list {
		if a.Key == key && a.Open() {
			return nil
		}
	}
	m.list = append(m.list, Alert{ID: int64(len(m.list) + 1), Key: key, Text: text, Cause: cause, OpenedAt: time.Now()})
	return nil
}

func (m *MemAlerts) Resolve(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.list {
		if m.list[i].Key == key && m.list[i].Open() {
			now := time.Now()
			m.list[i].ResolvedAt = &now
		}
	}
	return nil
}

// List is the open alerts first, then the resolved ones, newest first within each.
func (m *MemAlerts) List(context.Context) ([]Alert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var open, done []Alert
	for i := len(m.list) - 1; i >= 0; i-- {
		if !m.list[i].Open() {
			done = append(done, m.list[i])
		} else {
			open = append(open, m.list[i])
		}
	}
	return append(open, done...), nil
}

func (m *MemAlerts) Ack(_ context.Context, id int64, who string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.list {
		if m.list[i].ID == id {
			m.list[i].AckedBy = who
			return nil
		}
	}
	return fmt.Errorf("there is no alert %d", id)
}
