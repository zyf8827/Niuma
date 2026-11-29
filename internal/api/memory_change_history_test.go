package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/memory"
	"niuma/internal/store"
)

func TestMemoryChangeHistory_PagesAndShowsDiff(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	mem := memory.NewManager(t.TempDir())
	project := &domain.Project{ID: "p1", Key: "ERP"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	const role = domain.AgentRoleTicket
	old := memory.PinnedHeader + "\n\n- Keep this rule.  \n\n" + memory.LearnedHeader + "\n- Old experience.\n"
	newer := strings.Replace(old, "Old experience.", "New experience.", 1)
	sha1, err := mem.SaveHuman(ctx, project.Key, role, old, "admin", "setup")
	if err != nil {
		t.Fatal(err)
	}
	sha2, err := mem.SaveHuman(ctx, project.Key, role, newer, "admin", "revise")
	if err != nil {
		t.Fatal(err)
	}
	// Twelve changes one minute apart; the newest one is the second commit.
	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 12; i++ {
		commit := sha1
		if i == 12 {
			commit = sha2
		}
		change := &domain.AgentMemoryChange{
			ID: fmt.Sprintf("mchg%02d", i), ProjectID: project.ID, Role: role, GitCommit: commit,
			Actor: "human:admin", Summary: fmt.Sprintf("change %d", i), CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if err := st.RecordMemoryChange(ctx, change); err != nil {
			t.Fatal(err)
		}
	}

	authSvc := auth.NewService(st)
	handler := NewServer(config.Default(), st, authSvc, mem, nil, nil, slog.Default()).Router()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	viewer := &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}
	if err := st.CreateUser(ctx, viewer); err != nil {
		t.Fatal(err)
	}
	_, token, err := authSvc.Login(ctx, viewer.Username, "test")
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/agent-memory/ticket"+path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		var body map[string]any
		_ = json.Unmarshal(resp.Body.Bytes(), &body)
		return resp.Code, body
	}
	summaries := func(body map[string]any) []string {
		out := make([]string, 0)
		for _, item := range body["items"].([]any) {
			out = append(out, item.(map[string]any)["summary"].(string))
		}
		return out
	}

	// Without parameters the history holds the ten newest changes and their total.
	code, body := get("/changes")
	if code != http.StatusOK || body["total"] != float64(12) {
		t.Fatalf("status %d, body %v", code, body)
	}
	if got := summaries(body); len(got) != 10 || got[0] != "change 12" || got[9] != "change 3" {
		t.Fatalf("first page = %v", got)
	}
	newest := body["items"].([]any)[0].(map[string]any)
	if newest["created_at"] != "2026-11-29T12:12:00Z" || newest["git_commit"] != sha2 {
		t.Fatalf("newest change = %v", newest)
	}
	// The next page returns the two that are left, and a page past the end is empty.
	code, body = get("/changes?limit=10&offset=10")
	if code != http.StatusOK || body["total"] != float64(12) {
		t.Fatalf("status %d, body %v", code, body)
	}
	if got := summaries(body); len(got) != 2 || got[0] != "change 2" || got[1] != "change 1" {
		t.Fatalf("second page = %v", got)
	}
	if code, body = get("/changes?limit=10&offset=20"); code != http.StatusOK || len(body["items"].([]any)) != 0 {
		t.Fatalf("status %d, body %v", code, body)
	}

	// The diff of a commit shows the lines it changed, with no file-header noise
	// mistaken for a removed bullet.
	code, body = get("/changes/" + sha2 + "/diff")
	if code != http.StatusOK || body["commit"] != sha2 {
		t.Fatalf("status %d, body %v", code, body)
	}
	diff, _ := body["diff"].(string)
	if !strings.Contains(diff, "\n+- New experience.") || !strings.Contains(diff, "\n-- Old experience.\n") {
		t.Fatalf("diff = %q", diff)
	}
	// A commit nobody made, and a revision that is not an object name.
	if code, _ = get("/changes/abcdef0/diff"); code != http.StatusNotFound {
		t.Fatalf("unknown commit: status %d, want 404", code)
	}
	if code, _ = get("/changes/HEAD~1/diff"); code != http.StatusBadRequest {
		t.Fatalf("revision instead of commit: status %d, want 400", code)
	}
}
