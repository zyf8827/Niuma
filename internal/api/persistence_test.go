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

	"mendora/internal/auth"
	"mendora/internal/channel"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/media"
	"mendora/internal/store"
)

func TestPersistence_SystemConfigAuthSessionMediaAndDingTalkAcrossRestart(t *testing.T) {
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

	body := `{"llm":{"default_model_profile":"strong","role_default_profiles":{"dispatcher":"strong","ticket":"strong","curator":"strong","memory_reflect":"strong"},"providers":{"mimo":{"name":"MiMo","base_url":"https://api.xiaomimimo.com/v1","api_key":"sk-persist-secret"}},"model_profiles":{"strong":{"provider":"mimo","model":"mimo-v2.6-flash","max_context":128000}}}}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/system/config", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resp := httptest.NewRecorder()
	s1.Router().ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("PUT /system/config failed: %d %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "sk-persist-secret") {
		t.Fatalf("API response leaked provider api_key")
	}

	// Record DingTalk message and media vector on Server 1.
	if _, _, err := s1.ProcessDingTalkMessage(ctx, prj.ID, channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_persist_1", ConvType: channel.ConvGroup,
		PlatformMsgID: "msg_p1", SenderID: "u1", SenderName: "张三",
		SentAt: time.Now().UTC(), Kind: "picture", Text: "", MentionsBot: false,
	}, "https://oapi.dingtalk.com/robot/sendBySession?session=abc"); err != nil {
		t.Fatal(err)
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
	s2.dingtalk.mu.Lock()
	sess := s2.dingtalk.sessions[sessionKey(prj.ID, "cid_persist_1")]
	s2.dingtalk.mu.Unlock()
	if sess == nil || len(sess.window) != 1 || sess.window[0].PlatformMsgID != "msg_p1" {
		t.Fatalf("expected dingtalk session window to survive restart, got %+v", sess)
	}
}
