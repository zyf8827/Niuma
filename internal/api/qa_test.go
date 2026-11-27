package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestQARecordsRoute_ProjectScopedAndAuthenticated(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("testpass")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Active: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "p2"} {
		if err := st.CreateProject(ctx, &domain.Project{ID: id, Key: id}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveQARecord(ctx, domain.QARecord{ID: "qa_" + id, ProjectID: id, Question: "如何导出？", Status: domain.QAAnswered}); err != nil {
			t.Fatal(err)
		}
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "viewer", "testpass")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage.DataDir = t.TempDir()
	router := NewServer(cfg, st, authSvc, nil, nil, nil, slog.Default()).Router()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/qa-records?page=1", nil)
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", resp.Code)
	}
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resp = httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	var body struct {
		Items []domain.QARecord `json:"items"`
	}
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &body) != nil ||
		len(body.Items) != 1 || body.Items[0].ID != "qa_p1" {
		t.Fatalf("project QA response = %d %s", resp.Code, resp.Body)
	}
}
