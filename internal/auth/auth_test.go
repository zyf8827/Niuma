package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"niuma/internal/domain"
	"niuma/internal/store"
)

func newTestService(t *testing.T) (*Service, *store.MemoryStore) {
	t.Helper()
	st := store.NewMemoryStore()
	hash, err := HashPassword("secret6")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	u := &domain.User{
		ID: domain.NewID("usr"), Username: "alice", DisplayName: "Alice", AuthSource: domain.AuthLocal,
		PasswordHash: hash, Role: domain.RoleEngineer, Active: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := st.CreateUser(context.Background(), u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return NewService(st), st
}

func loginToken(t *testing.T, s *Service) string {
	t.Helper()
	_, tok, err := s.Login(context.Background(), "alice", "secret6")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	return tok
}

func setExpiry(t *testing.T, st *store.MemoryStore, tok string, expiresAt time.Time) {
	t.Helper()
	userID, _, err := st.GetSession(context.Background(), tok)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if err := st.CreateSession(context.Background(), tok, userID, expiresAt); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

func TestResolveSlidesNearExpiry(t *testing.T) {
	s, st := newTestService(t)
	tok := loginToken(t, s)

	// 剩余不足一半：应续期到完整 TTL。
	setExpiry(t, st, tok, time.Now().UTC().Add(sessionTTL/4))
	before := time.Now().UTC()
	if _, ok := s.Resolve(context.Background(), tok); !ok {
		t.Fatal("Resolve rejected a live session")
	}
	userID, expiresAt, err := st.GetSession(context.Background(), tok)
	if err != nil {
		t.Fatalf("GetSession after slide: %v", err)
	}
	if userID == "" {
		t.Fatal("session lost after slide")
	}
	if !expiresAt.After(before.Add(sessionTTL - time.Minute)) {
		t.Fatalf("session not extended to full TTL: %v", expiresAt)
	}
}

func TestResolveKeepsFreshSession(t *testing.T) {
	s, st := newTestService(t)
	tok := loginToken(t, s)

	// 剩余超过一半：不应改写有效期。
	fresh := time.Now().UTC().Add(sessionTTL - time.Hour)
	setExpiry(t, st, tok, fresh)
	if _, ok := s.Resolve(context.Background(), tok); !ok {
		t.Fatal("Resolve rejected a live session")
	}
	if _, expiresAt, err := st.GetSession(context.Background(), tok); err != nil || !expiresAt.Equal(fresh) {
		t.Fatalf("fresh session was rewritten: %v %v", expiresAt, err)
	}
}

func TestResolveRejectsExpiredSession(t *testing.T) {
	s, st := newTestService(t)
	tok := loginToken(t, s)

	setExpiry(t, st, tok, time.Now().UTC().Add(-time.Minute))
	if _, ok := s.Resolve(context.Background(), tok); ok {
		t.Fatal("Resolve accepted an expired session")
	}
	if _, _, err := st.GetSession(context.Background(), tok); err == nil {
		t.Fatal("expired session was not deleted")
	}
}

func TestRequireAuthRefreshesCookie(t *testing.T) {
	s, st := newTestService(t)
	tok := loginToken(t, s)
	userID, _, err := st.GetSession(context.Background(), tok)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}

	// 把有效期压到阈值之下，鉴权通过后续期且重发 Cookie。
	if err := s.store.CreateSession(context.Background(), tok, userID, time.Now().UTC().Add(sessionTTL/4)); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	rec := httptest.NewRecorder()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	s.RequireAuth(next).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("RequireAuth status = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	found := false
	for _, c := range cookies {
		if c.Name == CookieName && c.Value == tok && c.MaxAge == int(sessionTTL.Seconds()) {
			found = true
		}
	}
	if !found {
		t.Fatalf("session cookie not refreshed: %v", cookies)
	}
}
