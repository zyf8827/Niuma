package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mendora/internal/auth"
	"mendora/internal/config"
	"mendora/internal/domain"
	"mendora/internal/store"
)

func TestBuildAgentRuntime_Statuses(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "企业 ERP", Status: "active"}
	other := &domain.Project{ID: "prj_0", Key: "AAA", Name: "", Status: "archived"}
	tickets := []*domain.Ticket{
		{ID: "closed", ProjectID: prj.ID, Number: "ERP-9", Title: "已关闭", Status: domain.TicketStatusClosed, HandlingMode: domain.HandlingModeAI, LastActivityAt: now},
		{ID: "human", ProjectID: prj.ID, Number: "ERP-3", Title: "对账差异", Status: domain.TicketStatusHumanHandling, HandlingMode: domain.HandlingModeHuman, Priority: "P1", LastActivityAt: now},
		{ID: "hitl", ProjectID: prj.ID, Number: "ERP-1", Title: "调拨卡住", Status: domain.TicketStatusWaitingTechAssist, HandlingMode: domain.HandlingModeAI, Priority: "P2", LastActivityAt: now},
		{ID: "info", ProjectID: prj.ID, Number: "ERP-4", Title: "待补充", Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-time.Minute)},
		{ID: "live", ProjectID: prj.ID, Number: "ERP-2", Title: "导出失败", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, Priority: "P2", LastActivityAt: now.Add(-2 * time.Minute)},
		{ID: "stale", ProjectID: prj.ID, Number: "ERP-5", Title: "旧运行已结束", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-3 * time.Minute)},
		{ID: "queued", ProjectID: prj.ID, Number: "ERP-6", Title: "还没开始", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-4 * time.Minute)},
		{ID: "broken", ProjectID: prj.ID, Number: "ERP-7", Title: "运行失败", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now.Add(-5 * time.Minute)},
	}
	runs := []*domain.AgentRun{
		{ID: "old-running", ProjectID: prj.ID, TicketID: "live", Role: domain.AgentRoleTicket, Status: "running", Model: "old", StartedAt: now.Add(-time.Hour)},
		{ID: "live-run", ProjectID: prj.ID, TicketID: "live", Role: domain.AgentRoleTicket, Status: "running", Model: "deepseek-chat", StartedAt: now},
		{ID: "stale-run", ProjectID: prj.ID, TicketID: "stale", Role: domain.AgentRoleTicket, Status: "completed", Model: "deepseek-chat", StopReason: "yield", StartedAt: now.Add(-time.Minute)},
		{ID: "fail-run", ProjectID: prj.ID, TicketID: "broken", Role: domain.AgentRoleTicket, Status: "failed", StopReason: "model timeout", StartedAt: now},
	}
	jobs := []*domain.KBImportJob{
		{ID: "done", ProjectID: prj.ID, Filename: "old.zip", Status: domain.KBImportStatusCompleted, CreatedAt: now.Add(-time.Hour)},
		{ID: "active", ProjectID: prj.ID, Filename: "kb.zip", Status: domain.KBImportStatusRunning, RunID: "kb-run", Model: "migrator", CreatedAt: now},
	}

	snap := buildAgentRuntime([]*domain.Project{prj, other, nil}, tickets, runs, jobs)
	if snap.Summary.Projects != 2 || snap.Summary.Running != 2 || snap.Summary.Queued != 1 || snap.Summary.WaitingHuman != 1 || snap.Summary.WaitingInfo != 1 || snap.Summary.Silenced != 1 || snap.Summary.Failed != 1 {
		t.Fatalf("summary %+v", snap.Summary)
	}
	if snap.Projects[0].ProjectKey != "AAA" || snap.Projects[0].ProjectName != "AAA" || snap.Projects[0].Dispatcher.Status != "offline" {
		t.Fatalf("archived project: %+v", snap.Projects[0])
	}
	erp := snap.Projects[1]
	if erp.Channels[0].Kind != "dingtalk" || erp.Channels[0].Status != "standby" || erp.Channels[1].Status != "active" {
		t.Fatalf("channels: %+v", erp.Channels)
	}
	if erp.Dispatcher.Status != "offline" {
		t.Fatalf("dispatcher status %s", erp.Dispatcher.Status)
	}
	byID := map[string]RuntimeNode{}
	for _, node := range erp.Agents {
		byID[node.ID] = node
	}
	if _, ok := byID["closed"]; ok {
		t.Fatal("closed ticket is on the board")
	}
	if byID["live"].Status != "running" || byID["live"].RunID != "live-run" || byID["live"].Model != "deepseek-chat" {
		t.Fatalf("live agent: %+v", byID["live"])
	}
	if byID["stale"].Status != "idle" || byID["queued"].Status != "queued" || byID["broken"].Status != "failed" {
		t.Fatalf("ticket statuses: stale=%s queued=%s broken=%s", byID["stale"].Status, byID["queued"].Status, byID["broken"].Status)
	}
	if byID["hitl"].Status != "waiting_human" || byID["info"].Status != "waiting_info" || byID["human"].Status != "silenced" {
		t.Fatalf("hold statuses: %+v %+v %+v", byID["hitl"].Status, byID["info"].Status, byID["human"].Status)
	}
	if erp.Agents[0].ID != "live" || erp.Agents[1].ID != "broken" {
		t.Fatalf("order: %s then %s", erp.Agents[0].ID, erp.Agents[1].ID)
	}
	kb := byID[prj.ID+":kb_migrator"]
	if kb.Status != "running" || kb.Detail != "kb.zip" || kb.RunID != "kb-run" {
		t.Fatalf("kb node: %+v", kb)
	}
	if byID[prj.ID+":curator"].Status != "offline" || byID[prj.ID+":memory_reflect"].Status != "idle" {
		t.Fatal("support agents have the wrong idle state")
	}

	failedOnly := buildAgentRuntime([]*domain.Project{prj}, nil, nil, []*domain.KBImportJob{
		{ID: "bad", ProjectID: prj.ID, Filename: "bad.zip", Status: domain.KBImportStatusFailed, Error: "boom", CreatedAt: now},
	})
	if failedOnly.Projects[0].Agents[0].Status != "failed" || failedOnly.Summary.Failed != 1 {
		t.Fatalf("failed import: %+v", failedOnly.Projects[0].Agents[0])
	}
}

func TestAgentRuntime_RequiresLoginAndReturnsSnapshot(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProject(ctx, &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, &domain.Ticket{
		ID: "t1", ProjectID: "prj_1", Number: "ERP-1", Title: "导出失败",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
	}); err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st)
	_, token, err := authSvc.Login(ctx, "viewer", "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()

	anonymous := httptest.NewRequest(http.MethodGet, "/api/v1/agent-runtime", nil)
	anonResp := httptest.NewRecorder()
	handler.ServeHTTP(anonResp, anonymous)
	if anonResp.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status %d", anonResp.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/agent-runtime", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("status %d body %s", resp.Code, resp.Body)
	}
	var snap AgentRuntimeSnapshot
	if err := json.Unmarshal(resp.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Projects) != 1 || snap.Projects[0].Dispatcher.Status != "offline" || snap.Summary.Queued != 1 {
		t.Fatalf("snapshot %+v", snap)
	}
}
