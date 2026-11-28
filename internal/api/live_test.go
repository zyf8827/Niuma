package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

type lockedResponse struct {
	mu   sync.Mutex
	hdr  http.Header
	body bytes.Buffer
}

func (w *lockedResponse) Header() http.Header {
	if w.hdr == nil {
		w.hdr = make(http.Header)
	}
	return w.hdr
}
func (w *lockedResponse) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.Write(p)
}
func (w *lockedResponse) WriteHeader(int) {}
func (w *lockedResponse) Flush()          {}
func (w *lockedResponse) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

func TestLive_PushesTicketChangeAndFlow(t *testing.T) {
	st := store.NewMemoryStore()
	s := NewServer(config.Default(), st, auth.NewService(st), nil, nil, nil, slog.Default())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/live", nil).WithContext(ctx)
	rec := &lockedResponse{}
	done := make(chan struct{})
	go func() {
		s.handleLive(rec, req)
		close(done)
	}()

	waitFor := func(fragment string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(rec.String(), fragment) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %q in %s", fragment, rec.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("event: ready")
	if err := st.CreateTicket(context.Background(), &domain.Ticket{ID: "tkt_1", ProjectID: "prj_1"}); err != nil {
		t.Fatal(err)
	}
	waitFor(`"ticket_id":"tkt_1"`)
	if !strings.Contains(rec.String(), "event: status") {
		t.Fatalf("body %s", rec.String())
	}
	s.publishFlow("prj_1", "dispatcher", "tkt_1")
	waitFor(`event: flow` + "\n" + `data: {"kind":"flow","project_id":"prj_1","from":"dispatcher","to":"tkt_1"}`)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return")
	}
}
