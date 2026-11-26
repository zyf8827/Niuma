package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"mendora/internal/domain"
)

type SSEBroker struct {
	mu   sync.RWMutex
	subs map[string]map[chan *domain.AgentEvent]struct{}
}

func NewSSEBroker() *SSEBroker {
	return &SSEBroker{subs: make(map[string]map[chan *domain.AgentEvent]struct{})}
}

func (b *SSEBroker) Subscribe(runID string) (chan *domain.AgentEvent, func()) {
	ch := make(chan *domain.AgentEvent, 32)
	b.mu.Lock()
	if b.subs[runID] == nil {
		b.subs[runID] = make(map[chan *domain.AgentEvent]struct{})
	}
	b.subs[runID][ch] = struct{}{}
	b.mu.Unlock()

	cancel := func() {
		b.mu.Lock()
		if m, ok := b.subs[runID]; ok {
			delete(m, ch)
			if len(m) == 0 {
				delete(b.subs, runID)
			}
		}
		b.mu.Unlock()
		close(ch)
	}
	return ch, cancel
}

func (b *SSEBroker) Publish(ev *domain.AgentEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subs[ev.RunID] {
		select {
		case ch <- ev:
		default:
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, ev *domain.AgentEvent) {
	data, _ := json.Marshal(ev)
	fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, data)
	flusher.Flush()
}
