package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/harness/memory"
	"niuma/internal/media"
	"niuma/internal/store"
)

func TestPersistence_SystemConfigAuthSessionMediaAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st := store.NewMemoryStore()

	hash, err := auth.HashPassword("admin123")
	if err != nil {
		t.Fatal(err)
	}
	adminUser := &domain.User{
		ID: domain.NewID("usr"), Username: "admin", DisplayName: "管理员",
		Role: domain.RoleSuperAdmin, AuthSource: domain.AuthLocal, PasswordHash: hash, Active: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := st.CreateUser(ctx, adminUser); err != nil {
		t.Fatal(err)
	}

	prj := &domain.Project{
		ID: domain.NewID("prj"), Key: "PST", Name: "PersistTest",
		AgentConfig: domain.DefaultProjectAgentConfig(), Status: "active",
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	// 1. Login and update system config on Server 1.
	cfg1 := config.Default()
	cfg1.Storage.DataDir = dataDir
	auth1 := auth.NewService(st)
	_, token, err := auth1.Login(ctx, "admin", "admin123")
	if err != nil {
		t.Fatal(err)
	}
	s1 := NewServer(cfg1, st, auth1, memory.NewManager(dataDir), nil, nil, slog.Default())

	body := `{"llm":{"default_model_profile":"strong","default_fallback_profiles":["backup"],"role_fallback_profiles":{"ticket":["backup"]},"role_default_profiles":{"dispatcher":"strong","ticket":"strong","curator":"strong","memory_reflect":"strong"},"providers":{"mimo":{"name":"MiMo","preset":"mimo","base_url":"https://api.xiaomimimo.com/v1","api_key":"sk-persist-secret"},"mimo_2":{"name":"MiMo Backup","preset":"mimo","base_url":"https://api.xiaomimimo.com/v1","api_key":"sk-backup-secret"}},"model_profiles":{"strong":{"provider":"mimo","model":"mimo-v2.6-flash","max_context":128000},"backup":{"provider":"mimo_2","model":"mimo-v2.6-pro"}}}}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/system/config", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resp := httptest.NewRecorder()
	s1.Router().ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("PUT /system/config failed: %d %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "sk-persist-secret") || strings.Contains(resp.Body.String(), "sk-backup-secret") {
		t.Fatalf("API response leaked provider api_key")
	}

	projectConfigPath := "/api/v1/projects/" + prj.ID + "/agent-config"
	projectConfig := httptest.NewRequest(http.MethodPut, projectConfigPath, strings.NewReader(`{"models":{"role_fallback_profiles":{"ticket":["strong"]}}}`))
	projectConfig.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	projectResp := httptest.NewRecorder()
	s1.Router().ServeHTTP(projectResp, projectConfig)
	if projectResp.Code != http.StatusOK {
		t.Fatalf("project fallback save failed: %d %s", projectResp.Code, projectResp.Body.String())
	}

	s1.mediaIndex.Upsert(media.MediaRecord{
		ProjectID: prj.ID, TicketID: "tkt_1", FileID: "f_1", Caption: "报错截图", Vector: []float32{1, 0},
	})

	// Seed an interrupted kb_import_job & agent_run.
	if err := st.CreateKBImportJob(ctx, &domain.KBImportJob{
		ID: domain.NewID("kbimp"), ProjectID: prj.ID, Filename: "faq.zip", Status: domain.KBImportStatusRunning, Actor: "human:admin",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{
		ID: domain.NewID("arun"), ProjectID: prj.ID, Role: domain.AgentRoleKBMigrator, Status: "running", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Simulate full backend restart with fresh config, fresh auth.Service, fresh Server.
	cfg2 := config.Default()
	cfg2.Storage.DataDir = dataDir
	if err := config.ApplyRuntimeConfig(dataDir, cfg2); err != nil {
		t.Fatalf("ApplyRuntimeConfig failed: %v", err)
	}
	if cfg2.LLM.Providers["mimo"].APIKey != "sk-persist-secret" {
		t.Fatalf("expected persisted APIKey to reload, got %q", cfg2.LLM.Providers["mimo"].APIKey)
	}
	if backup := cfg2.LLM.Providers["mimo_2"]; backup.Preset != "mimo" || backup.APIKey != "sk-backup-secret" || cfg2.LLM.ModelProfiles["backup"].Provider != "mimo_2" {
		t.Fatal("expected the backup connection and its credential to persist independently")
	}

	if got := cfg2.LLM.RoleFallbackProfiles["ticket"]; len(got) != 1 || got[0] != "backup" {
		t.Fatalf("expected the ticket fallback configuration to reload, got %v", got)
	}
	if got := cfg2.LLM.DefaultFallbackProfiles; len(got) != 1 || got[0] != "backup" {
		t.Fatalf("expected global fallback configuration to reload, got %v", got)
	}
	storedProject, err := st.GetProject(ctx, prj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := storedProject.AgentConfig.Models.RoleFallbackProfiles["ticket"]; len(got) != 1 || got[0] != "strong" {
		t.Fatalf("expected saved project fallback, got %v", got)
	}

	info, err := os.Stat(filepath.Join(dataDir, "system_config.yaml"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected system_config.yaml with 0600 perms, got err=%v mode=%v", err, info.Mode().Perm())
	}

	auth2 := auth.NewService(st)
	if u, ok := auth2.Resolve(ctx, token); !ok || u.Username != "admin" {
		t.Fatalf("expected login session to survive restart, got ok=%v user=%+v", ok, u)
	}

	recovered, err := st.FailInterruptedRuns(ctx, "服务重启导致中断")
	if err != nil || recovered != 2 {
		t.Fatalf("expected 2 interrupted runs recovered, got %d err=%v", recovered, err)
	}

	s2 := NewServer(cfg2, st, auth2, memory.NewManager(dataDir), nil, nil, slog.Default())
	if hits := s2.mediaIndex.SearchSimilar(prj.ID, []float32{1, 0}, 3); len(hits) != 1 || hits[0].FileID != "f_1" {
		t.Fatalf("expected media index to survive restart, got %+v", hits)
	}
}
