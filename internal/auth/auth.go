package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"niuma/internal/domain"
	"niuma/internal/store"
)

const CookieName = "niuma_session"

type ctxKey struct{}

type sessionEntry struct {
	UserID    string
	ExpiresAt time.Time
}

type Service struct {
	store    store.Store
	mu       sync.RWMutex
	sessions map[string]sessionEntry
	ttl      time.Duration
}

// 登录会话默认有效期。Resolve 校验通过时若剩余有效期不足一半就滑动续期，
// 只要用户持续有操作，会话就一直不会过期。
const sessionTTL = 30 * 24 * time.Hour

func NewService(st store.Store) *Service {
	return &Service{
		store:    st,
		sessions: make(map[string]sessionEntry),
		ttl:      sessionTTL,
	}
}

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

func (s *Service) Login(ctx context.Context, username, password string) (*domain.User, string, error) {
	u, err := s.store.GetUserByUsername(ctx, username)
	if err != nil || !u.Active {
		return nil, "", store.ErrNotFound
	}
	if !CheckPassword(u.PasswordHash, password) {
		return nil, "", store.ErrNotFound
	}
	return u, s.newSession(u), nil
}

func (s *Service) newSession(u *domain.User) string {
	tok := randomToken()
	exp := time.Now().UTC().Add(s.ttl)
	if err := s.store.CreateSession(context.Background(), tok, u.ID, exp); err == nil {
		return tok
	}
	s.mu.Lock()
	s.sessions[tok] = sessionEntry{UserID: u.ID, ExpiresAt: exp}
	s.mu.Unlock()
	return tok
}

func (s *Service) Logout(token string) {
	_ = s.store.DeleteSession(context.Background(), token)
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

func (s *Service) Resolve(ctx context.Context, token string) (*domain.User, bool) {
	if token == "" {
		return nil, false
	}
	userID, expiresAt, err := s.store.GetSession(ctx, token)
	if err != nil {
		s.mu.RLock()
		entry, ok := s.sessions[token]
		s.mu.RUnlock()
		if !ok {
			return nil, false
		}
		userID = entry.UserID
		expiresAt = entry.ExpiresAt
	}
	if time.Now().UTC().After(expiresAt) {
		_ = s.store.DeleteSession(ctx, token)
		return nil, false
	}
	// 滑动续期：剩余有效期不足一半时延长到完整 TTL。阈值避免每个请求都写库，
	// 活跃用户最多每半个 TTL 触发一次写入。store 不可用时同步内存兜底表。
	if time.Now().UTC().Add(s.ttl / 2).After(expiresAt) {
		expiresAt = time.Now().UTC().Add(s.ttl)
		if err := s.store.CreateSession(ctx, token, userID, expiresAt); err != nil {
			s.mu.Lock()
			s.sessions[token] = sessionEntry{UserID: userID, ExpiresAt: expiresAt}
			s.mu.Unlock()
		}
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil || !u.Active {
		return nil, false
	}
	return u, true
}

func (s *Service) SetSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.ttl.Seconds()),
	})
}

func (s *Service) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(CookieName)
		if err != nil {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		u, ok := s.Resolve(r.Context(), c.Value)
		if !ok {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		// Cookie 有效期跟随最近一次操作，避免服务端会话仍在续期而浏览器 Cookie 先过期。
		s.SetSessionCookie(w, c.Value)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	})
}

func CurrentUser(ctx context.Context) *domain.User {
	u, _ := ctx.Value(ctxKey{}).(*domain.User)
	return u
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
