package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"niuma/internal/auth"
	"niuma/internal/config"
	"niuma/internal/domain"
	"niuma/internal/store"
)

func TestSummarizeModelUsage_TicketReportOmitsRolesAndCountsUndatedUsage(t *testing.T) {
	usage := []store.LLMUsage{
		{Day: "2026-11-26", Model: "deepseek-chat", Role: "ticket", Calls: 2, TokensIn: 14, CachedTokensIn: 9, TokensOut: 3},
		{Day: "2026-11-26", Model: "qwen-plus", Role: "ticket", TokensIn: 5, TokensOut: 1},
	}

	ticket := summarizeModelUsage(usage, "t1")
	if ticket.Totals.Calls != 2 || ticket.Totals.TokensIn != 19 || ticket.Totals.CachedTokensIn != 9 || ticket.Totals.TokensOut != 4 {
		t.Fatalf("ticket totals %+v", ticket.Totals)
	}
	if len(ticket.Roles) != 0 || len(ticket.Models) != 2 || ticket.Models[0].Key != "deepseek-chat" || ticket.Models[1].Calls != 0 {
		t.Fatalf("ticket rows %+v", ticket)
	}

	// Every agent belongs to the system report, and usage with no day still counts.
	system := summarizeModelUsage(append(usage,
		store.LLMUsage{Model: "qwen-plus", Role: "dispatcher", Calls: 1, TokensIn: 8, TokensOut: 3},
		store.LLMUsage{TokensIn: 100, TokensOut: 100},
	), "")
	if system.Totals.Calls != 3 || system.Totals.TokensIn != 127 || system.Totals.TokensOut != 107 {
		t.Fatalf("system totals %+v", system.Totals)
	}
	// Rows are sorted by tokens: the undated usage is the largest slice here.
	if len(system.Roles) != 3 || system.Roles[0].Key != "unknown" || system.Roles[1].Key != "ticket" || system.Roles[2].Calls != 1 {
		t.Fatalf("roles %+v", system.Roles)
	}
	// The dispatcher call and the ticket's early run share a model row.
	if len(system.Models) != 3 || system.Models[0].Key != "未命名模型" || system.Models[0].Calls != 0 || system.Models[2].Key != "qwen-plus" || system.Models[2].Calls != 1 || system.Models[2].TokensIn != 13 {
		t.Fatalf("models %+v", system.Models)
	}
}

func TestSummarizeModelUsage_PeriodBuckets(t *testing.T) {
	// The store has already summed each Beijing day; buckets follow the day keys.
	usage := []store.LLMUsage{
		{Day: "2026-11-26", Model: "m", Role: "ticket", Calls: 1, TokensIn: 10, TokensOut: 1},
		{Day: "2026-11-26", Model: "old", Role: "ticket", TokensIn: 5, TokensOut: 2},
		{Day: "2026-11-27", Model: "m", Role: "dispatcher", Calls: 1, TokensIn: 4, TokensOut: 2},
		{Day: "2026-11-30", Model: "m", Role: "dispatcher", Calls: 1, TokensIn: 7, TokensOut: 1},
		{Day: "2026-12-01", Model: "m", Role: "curator", Calls: 1, TokensIn: 3, TokensOut: 1},
		{Model: "m", Role: "dispatcher", Calls: 1, TokensIn: 100, TokensOut: 100},
	}

	all := summarizeModelUsage(usage, "")
	if all.Totals.Calls != 5 || all.Totals.TokensIn != 129 || all.Totals.TokensOut != 107 {
		t.Fatalf("totals %+v", all.Totals)
	}
	checkBuckets(t, "days", all.Days, []ModelUsageBucket{
		{Start: "2026-11-26", Calls: 1, TokensIn: 15, TokensOut: 3},
		{Start: "2026-11-27", Calls: 1, TokensIn: 4, TokensOut: 2},
		{Start: "2026-11-30", Calls: 1, TokensIn: 7, TokensOut: 1},
		{Start: "2026-12-01", Calls: 1, TokensIn: 3, TokensOut: 1},
	})
	checkBuckets(t, "weeks", all.Weeks, []ModelUsageBucket{
		{Start: "2026-11-23", Calls: 2, TokensIn: 19, TokensOut: 5},
		{Start: "2026-11-30", Calls: 2, TokensIn: 10, TokensOut: 2},
	})
	checkBuckets(t, "months", all.Months, []ModelUsageBucket{
		{Start: "2026-11", Calls: 3, TokensIn: 26, TokensOut: 6},
		{Start: "2026-12", Calls: 1, TokensIn: 3, TokensOut: 1},
	})

	ticket := summarizeModelUsage(usage[:2], "t1")
	if ticket.Totals.Calls != 1 || ticket.Totals.TokensIn != 15 || ticket.Totals.TokensOut != 3 {
		t.Fatalf("ticket totals %+v", ticket.Totals)
	}
	checkBuckets(t, "ticket days", ticket.Days, []ModelUsageBucket{
		{Start: "2026-11-26", Calls: 1, TokensIn: 15, TokensOut: 3},
	})
	if len(all.Days[0].Models) != 2 || all.Days[0].Models[0].Key != "m" || all.Days[0].Models[0].TokensIn != 10 || all.Days[0].Models[1].Key != "old" || all.Days[0].Models[1].Calls != 0 {
		t.Fatalf("day models %+v", all.Days[0].Models)
	}
	if len(all.Weeks[0].Models) != 0 {
		t.Fatalf("week models %+v", all.Weeks[0].Models)
	}
}

func checkBuckets(t *testing.T, name string, got, want []ModelUsageBucket) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s len %d %+v", name, len(got), got)
	}
	for i := range want {
		if got[i].Start != want[i].Start || got[i].Calls != want[i].Calls || got[i].TokensIn != want[i].TokensIn || got[i].TokensOut != want[i].TokensOut {
			t.Fatalf("%s[%d] got %+v", name, i, got[i])
		}
	}
}

func TestBuildAgentRuntime_TicketUsage(t *testing.T) {
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP", Status: "active"}
	tickets := []*domain.Ticket{{
		ID: "live", ProjectID: prj.ID, Number: "ERP-1", Title: "导出失败",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, LastActivityAt: now,
	}}
	runs := []*domain.AgentRun{{
		ID: "run-ticket", ProjectID: prj.ID, TicketID: "live", Role: domain.AgentRoleTicket,
		Status: "running", Model: "deepseek-chat", StartedAt: now,
	}}
	usage := []store.TicketLLMUsage{
		{TicketID: "live", Calls: 1, TokensIn: 30, CachedTokensIn: 20, TokensOut: 10},
		{TicketID: "elsewhere", Calls: 9, TokensIn: 999, TokensOut: 999},
	}
	snap := buildAgentRuntime([]*domain.Project{prj}, tickets, runs, nil, usage, now, config.DefaultTicketPoolIdleDays)
	node := snap.Projects[0].Agents[0]
	if node.ID != "live" || node.Calls != 1 || node.TokensIn != 30 || node.CachedTokensIn != 20 || node.TokensOut != 10 {
		t.Fatalf("ticket card %+v", node)
	}
}

func TestUsageReloadLimiter_OneNoticePerRunPerInterval(t *testing.T) {
	var limiter usageReloadLimiter
	start := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	if !limiter.allow("run-a", start) {
		t.Fatal("the first call of a run must notify")
	}
	if limiter.allow("run-a", start.Add(time.Second)) {
		t.Fatal("a second call inside the interval must stay quiet")
	}
	if !limiter.allow("run-b", start.Add(time.Second)) {
		t.Fatal("another run has its own slot")
	}
	if !limiter.allow("run-a", start.Add(usageReloadInterval)) {
		t.Fatal("a call after the interval must notify")
	}
	limiter.allow("run-old", start)
	// Every other run has been quiet for a lifespan, so only run-a keeps a slot.
	if !limiter.allow("run-a", start.Add(usageReloadLifespan+time.Second)) || len(limiter.last) != 1 {
		t.Fatalf("expired slots are dropped: %+v", limiter.last)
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
	if err := st.AppendLLMCall(ctx, &domain.LLMCall{ID: "c1", ProjectID: "prj_1", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 10, CachedTokensIn: 7, TokensOut: 2, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendLLMCall(ctx, &domain.LLMCall{ID: "c2", ProjectID: "prj_1", Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 8, CachedTokensIn: 4, TokensOut: 3, CreatedAt: now}); err != nil {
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
	if ticket.Totals.Calls != 1 || ticket.Totals.TokensIn != 10 || ticket.Totals.CachedTokensIn != 7 || ticket.Totals.TokensOut != 2 {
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
	if system.Totals.Calls != 2 || system.Totals.TokensIn != 18 || system.Totals.CachedTokensIn != 11 || system.Totals.TokensOut != 5 {
		t.Fatalf("system report %+v", system.Totals)
	}
}
