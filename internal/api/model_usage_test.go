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

func TestSummarizeModelUsage_TicketAgentOnlyAndHistoricalRuns(t *testing.T) {
	calls := []*domain.LLMCall{
		{TicketID: "t1", RunID: "r1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 10, TokensOut: 2},
		{TicketID: "t1", RunID: "r1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 4, TokensOut: 1},
		{Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 8, TokensOut: 3},
		{TicketID: "t1", Role: domain.AgentRoleCurator, Model: "deepseek-chat", TokensIn: 7, TokensOut: 1},
	}
	runs := []*domain.AgentRun{
		{ID: "r1", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 100, TokensOut: 50},
		{ID: "old", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "qwen-plus", TokensIn: 5, TokensOut: 1},
		{ID: "disp", Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 20, TokensOut: 2},
	}

	ticket := summarizeModelUsage(calls, runs, "t1")
	if ticket.Totals.Calls != 2 || ticket.Totals.TokensIn != 19 || ticket.Totals.TokensOut != 4 {
		t.Fatalf("ticket totals %+v", ticket.Totals)
	}
	if len(ticket.Roles) != 0 || len(ticket.Models) != 2 {
		t.Fatalf("ticket rows %+v", ticket)
	}

	all := summarizeModelUsage(calls, runs, "")
	if all.Totals.Calls != 4 || all.Totals.TokensIn != 54 || all.Totals.TokensOut != 10 {
		t.Fatalf("system totals %+v", all.Totals)
	}
	if len(all.Roles) != 3 {
		t.Fatalf("roles %+v", all.Roles)
	}
}

func TestBuildAgentRuntime_TicketUsageIgnoresDispatcher(t *testing.T) {
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}
	tickets := []*domain.Ticket{{
		ID: "live", ProjectID: prj.ID, Number: "ERP-1", Title: "导出失败",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now,
	}}
	runs := []*domain.AgentRun{{
		ID: "run-ticket", ProjectID: prj.ID, TicketID: "live", Role: domain.AgentRoleTicket,
		Status: "running", Model: "deepseek-chat", TokensIn: 100, TokensOut: 40, StartedAt: now,
	}}
	calls := []*domain.LLMCall{
		{TicketID: "live", RunID: "run-ticket", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 30, TokensOut: 10},
		{ProjectID: prj.ID, Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 999, TokensOut: 999},
		{TicketID: "live", Role: domain.AgentRoleCurator, Model: "deepseek-chat", TokensIn: 50, TokensOut: 5},
	}
	snap := buildAgentRuntime([]*domain.Project{prj}, tickets, runs, nil, calls)
	node := snap.Projects[0].Agents[0]
	if node.ID != "live" || node.Calls != 1 || node.TokensIn != 30 || node.TokensOut != 10 {
		t.Fatalf("ticket card %+v", node)
	}
}

func TestModelUsage_AuthAndTicketScope(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	hash, err := auth.HashPassword("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "viewer", Username: "viewer", PasswordHash: hash, Role: domain.RoleViewer, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(ctx, &domain.User{ID: "admin", Username: "admin", PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProject(ctx, &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTicket(ctx, &domain.Ticket{ID: "t1", ProjectID: "prj_1", Number: "ERP-1", Title: "导出", Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.AppendLLMCall(ctx, &domain.LLMCall{ID: "c1", ProjectID: "prj_1", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 10, TokensOut: 2, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendLLMCall(ctx, &domain.LLMCall{ID: "c2", ProjectID: "prj_1", Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 8, TokensOut: 3, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st)
	_, viewerToken, err := authSvc.Login(ctx, "viewer", "test")
	if err != nil {
		t.Fatal(err)
	}
	_, adminToken, err := authSvc.Login(ctx, "admin", "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(config.Default(), st, authSvc, nil, nil, nil, slog.Default()).Router()

	do := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		return resp
	}

	if resp := do("/api/v1/system/model-usage", ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status %d", resp.Code)
	}
	if resp := do("/api/v1/system/model-usage", viewerToken); resp.Code != http.StatusForbidden {
		t.Fatalf("viewer system status %d", resp.Code)
	}
	ticketResp := do("/api/v1/tickets/t1/model-usage", viewerToken)
	if ticketResp.Code != http.StatusOK {
		t.Fatalf("ticket status %d body %s", ticketResp.Code, ticketResp.Body)
	}
	var ticket ModelUsageReport
	if err := json.Unmarshal(ticketResp.Body.Bytes(), &ticket); err != nil {
		t.Fatal(err)
	}
	if ticket.Totals.Calls != 1 || ticket.Totals.TokensIn != 10 || ticket.Totals.TokensOut != 2 {
		t.Fatalf("ticket report %+v", ticket.Totals)
	}
	systemResp := do("/api/v1/system/model-usage", adminToken)
	if systemResp.Code != http.StatusOK {
		t.Fatalf("system status %d body %s", systemResp.Code, systemResp.Body)
	}
	var system ModelUsageReport
	if err := json.Unmarshal(systemResp.Body.Bytes(), &system); err != nil {
		t.Fatal(err)
	}
	if system.Totals.Calls != 2 || system.Totals.TokensIn != 18 || system.Totals.TokensOut != 5 {
		t.Fatalf("system report %+v", system.Totals)
	}
}
