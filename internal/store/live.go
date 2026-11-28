package store

import "sync"

// Change is a coarse notice that a status view should reload.
// Agent step progress stays on the per-run event stream.
type Change struct {
	Kind      string `json:"kind"` // ticket | run | usage | kb_import | refresh | flow
	ProjectID string `json:"project_id,omitempty"`
	TicketID  string `json:"ticket_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
}

// Notifier is called after a ticket, agent run, or knowledge import write commits.
type Notifier func(Change)

type changeBus struct {
	mu sync.RWMutex
	fn Notifier
}

func (b *changeBus) set(fn Notifier) {
	b.mu.Lock()
	b.fn = fn
	b.mu.Unlock()
}

func (b *changeBus) emit(c Change) {
	b.mu.RLock()
	fn := b.fn
	b.mu.RUnlock()
	if fn != nil {
		fn(c)
	}
}
