package store

import (
	"context"
	"testing"
	"time"

	"mendora/internal/domain"
)

func TestMemoryStore_SumLLMUsage_TicketAgentAndRunsBeforeCalls(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	for _, c := range []*domain.LLMCall{
		{ID: "c1", TicketID: "t1", RunID: "r1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 10, TokensOut: 2},
		{ID: "c2", TicketID: "t1", RunID: "r1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 4, TokensOut: 1},
		{ID: "c3", Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 8, TokensOut: 3},
		{ID: "c4", TicketID: "t1", Role: domain.AgentRoleCurator, Model: "deepseek-chat", TokensIn: 7, CachedTokensIn: 3, TokensOut: 1},
	} {
		if err := st.AppendLLMCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []*domain.AgentRun{
		{ID: "r1", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 100, TokensOut: 50},
		{ID: "old", TicketID: "t1", Role: domain.AgentRoleTicket, Model: "qwen-plus", TokensIn: 5, TokensOut: 1},
		{ID: "disp", Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 20, TokensOut: 2},
	} {
		if err := st.CreateAgentRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	// A run with recorded calls must not be counted twice, and a run without any adds tokens only.
	system, err := st.SumLLMUsage(ctx, LLMUsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(system) != 4 {
		t.Fatalf("system groups %+v", system)
	}
	checkLLMUsage(t, "ticket agent", findLLMUsage(system, "", "deepseek-chat", "ticket"), LLMUsage{Model: "deepseek-chat", Role: "ticket", Calls: 2, TokensIn: 14, TokensOut: 3})
	checkLLMUsage(t, "run before calls", findLLMUsage(system, "", "qwen-plus", "ticket"), LLMUsage{Model: "qwen-plus", Role: "ticket", TokensIn: 5, TokensOut: 1})
	checkLLMUsage(t, "curator on ticket", findLLMUsage(system, "", "deepseek-chat", "curator"), LLMUsage{Model: "deepseek-chat", Role: "curator", Calls: 1, TokensIn: 7, CachedTokensIn: 3, TokensOut: 1})
	checkLLMUsage(t, "dispatcher", findLLMUsage(system, "", "qwen-plus", "dispatcher"), LLMUsage{Model: "qwen-plus", Role: "dispatcher", Calls: 1, TokensIn: 28, TokensOut: 5})

	// Only the ticket agent of that ticket belongs to a ticket report.
	ticket, err := st.SumLLMUsage(ctx, LLMUsageFilter{TicketID: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ticket) != 2 {
		t.Fatalf("ticket groups %+v", ticket)
	}
	checkLLMUsage(t, "ticket calls", ticket[0], LLMUsage{Model: "deepseek-chat", Role: "ticket", Calls: 2, TokensIn: 14, TokensOut: 3})
	checkLLMUsage(t, "ticket run before calls", ticket[1], LLMUsage{Model: "qwen-plus", Role: "ticket", TokensIn: 5, TokensOut: 1})
}

func TestMemoryStore_SumLLMUsage_BeijingDays(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	thu := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)  // 2026-11-26 23:00 Beijing
	fri := time.Date(2026, 11, 26, 16, 30, 0, 0, time.UTC) // 2026-11-27 00:30 Beijing
	for _, c := range []*domain.LLMCall{
		{ID: "c1", Role: domain.AgentRoleDispatcher, Model: "m", TokensIn: 10, TokensOut: 1, CreatedAt: thu},
		{ID: "c2", Role: domain.AgentRoleDispatcher, Model: "m", TokensIn: 4, TokensOut: 2, CreatedAt: fri},
		{ID: "c3", Role: domain.AgentRoleDispatcher, Model: "m", TokensIn: 100, TokensOut: 100},
	} {
		if err := st.AppendLLMCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	usage, err := st.SumLLMUsage(ctx, LLMUsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 3 {
		t.Fatalf("groups %+v", usage)
	}
	checkLLMUsage(t, "late evening stays on its day", findLLMUsage(usage, "2026-11-26", "m", "dispatcher"), LLMUsage{Day: "2026-11-26", Model: "m", Role: "dispatcher", Calls: 1, TokensIn: 10, TokensOut: 1})
	checkLLMUsage(t, "past midnight starts the next day", findLLMUsage(usage, "2026-11-27", "m", "dispatcher"), LLMUsage{Day: "2026-11-27", Model: "m", Role: "dispatcher", Calls: 1, TokensIn: 4, TokensOut: 2})
	checkLLMUsage(t, "no timestamp has no day", findLLMUsage(usage, "", "m", "dispatcher"), LLMUsage{Model: "m", Role: "dispatcher", Calls: 1, TokensIn: 100, TokensOut: 100})
}

func TestMemoryStore_SumLLMUsageByTicket_CountsOnlyTicketAgents(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	for _, c := range []*domain.LLMCall{
		{ID: "c1", TicketID: "live", RunID: "run-ticket", Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 30, CachedTokensIn: 20, TokensOut: 10, CreatedAt: now},
		{ID: "c2", Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 999, CachedTokensIn: 500, TokensOut: 999, CreatedAt: now},
		{ID: "c3", TicketID: "live", Role: domain.AgentRoleCurator, Model: "deepseek-chat", TokensIn: 50, TokensOut: 5, CreatedAt: now},
	} {
		if err := st.AppendLLMCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{ID: "run-ticket", TicketID: "live", Role: domain.AgentRoleTicket, Status: "running", Model: "deepseek-chat", TokensIn: 100, TokensOut: 40, StartedAt: now}); err != nil {
		t.Fatal(err)
	}

	usage, err := st.SumLLMUsageByTicket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 1 {
		t.Fatalf("ticket usage %+v", usage)
	}
	if got := usage[0]; got.TicketID != "live" || got.Calls != 1 || got.TokensIn != 30 || got.CachedTokensIn != 20 || got.TokensOut != 10 {
		t.Fatalf("ticket usage %+v", got)
	}
}

func findLLMUsage(usage []LLMUsage, day, model, role string) LLMUsage {
	for _, u := range usage {
		if u.Day == day && u.Model == model && u.Role == role {
			return u
		}
	}
	return LLMUsage{Model: "missing " + day + " " + model + " " + role}
}

func checkLLMUsage(t *testing.T, name string, got, want LLMUsage) {
	t.Helper()
	if got != want {
		t.Fatalf("%s got %+v want %+v", name, got, want)
	}
}
