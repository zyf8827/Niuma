package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"niuma/internal/auth"
	"niuma/internal/store"
)

// LiveBroker fans out coarse status changes. A full subscriber buffer is replaced
// with one refresh notice so a slow client reloads instead of applying a gap.
type LiveBroker struct {
	mu   sync.Mutex
	subs map[chan store.Change]struct{}
}

func NewLiveBroker() *LiveBroker {
	return &LiveBroker{subs: make(map[chan store.Change]struct{})}
}

func (b *LiveBroker) Subscribe() (chan store.Change, func()) {
	ch := make(chan store.Change, 8)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	cancel := func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
		close(ch)
	}
	return ch, cancel
}

func (b *LiveBroker) Publish(c store.Change) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- c:
		default:
			if c.Kind == "flow" {
				continue
			}
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- store.Change{Kind: "refresh"}:
			default:
			}
		}
	}
}

func imFlowNode(accountID, platform string) string {
	if accountID != "" {
		return accountID
	}
	return platform
}

func (s *Server) publishFlow(projectID, from, to string) {
	if s.live != nil && projectID != "" {
		s.live.Publish(store.Change{Kind: "flow", ProjectID: projectID, From: from, To: to})
	}
}

func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	ch, unsubscribe := s.live.Subscribe()
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, "event: ready\ndata: {}\n\n")
	flusher.Flush()

	token := ""
	if cookie, err := r.Cookie(auth.CookieName); err == nil {
		token = cookie.Value
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, ok := s.auth.Resolve(r.Context(), token); !ok {
				return
			}
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case change, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(change)
			if err != nil {
				continue
			}
			kind := "status"
			if change.Kind == "flow" {
				kind = "flow"
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
