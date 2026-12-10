package events

import (
	"container/list"
	"context"
	"sync"
)

// DedupeStore lembra os eventos já tratados: o mesmo evento pode chegar
// pelo webhook e pelo agente, e de novo depois de uma queda (entrega pelo
// menos uma vez). Deduplique pelo id.
type DedupeStore interface {
	Seen(ctx context.Context, eventID string) (bool, error)
	Mark(ctx context.Context, eventID string) error
}

// MemoryDedupe lembra os últimos max ids em memória.
type MemoryDedupe struct {
	mu    sync.Mutex
	max   int
	order *list.List
	ids   map[string]*list.Element
}

// NewMemoryDedupe cria o dedupe em memória (max <= 0: 10.000 ids).
func NewMemoryDedupe(maxIDs int) *MemoryDedupe {
	if maxIDs <= 0 {
		maxIDs = 10_000
	}
	return &MemoryDedupe{max: maxIDs, order: list.New(), ids: map[string]*list.Element{}}
}

// Seen implementa DedupeStore.
func (m *MemoryDedupe) Seen(_ context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.ids[id]
	return ok, nil
}

// Mark implementa DedupeStore.
func (m *MemoryDedupe) Mark(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.ids[id]; ok {
		return nil
	}
	m.ids[id] = m.order.PushBack(id)
	if m.order.Len() > m.max {
		oldest := m.order.Front()
		m.order.Remove(oldest)
		delete(m.ids, oldest.Value.(string))
	}
	return nil
}
