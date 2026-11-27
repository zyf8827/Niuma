package store

import (
	"os"
	"sync"
	"testing"
	"time"

	"mendora/internal/domain"
)

// llmUsageFixture holds the identifiers a seeded usage scenario needs to be read back.
type llmUsageFixture struct {
	projectID string
	ticketA   string
	ticketB   string
}

// seedLLMUsage records four calls and the run they belong to. With early it also
// records runs that carry tokens but no call. Times cross Beijing midnight.
func seedLLMUsage(t *testing.T, st Store, early bool) llmUsageFixture {
	t.Helper()
	ctx := t.Context()
	fx := llmUsageFixture{projectID: domain.NewID("prj"), ticketA: domain.NewID("tkt"), ticketB: domain.NewID("tkt")}
	if err := st.CreateProject(ctx, &domain.Project{ID: fx.projectID, Key: domain.NewID("TEST"), Name: "usage", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	day1 := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)  // 2026-11-26 23:00 Beijing
	day2 := time.Date(2026, 11, 26, 16, 30, 0, 0, time.UTC) // 2026-11-27 00:30 Beijing
	covered := domain.NewID("arun")
	for _, c := range []*domain.LLMCall{
		{ID: domain.NewID("lcall"), ProjectID: fx.projectID, TicketID: fx.ticketA, RunID: covered, Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 10, CachedTokensIn: 4, TokensOut: 2, CreatedAt: day1},
		{ID: domain.NewID("lcall"), ProjectID: fx.projectID, TicketID: fx.ticketA, RunID: covered, Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 4, TokensOut: 1, CreatedAt: day2},
		{ID: domain.NewID("lcall"), ProjectID: fx.projectID, Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 8, CachedTokensIn: 8, TokensOut: 3, CreatedAt: day1},
		{ID: domain.NewID("lcall"), ProjectID: fx.projectID, TicketID: fx.ticketA, Role: domain.AgentRoleCurator, Model: "deepseek-chat", TokensIn: 7, TokensOut: 1, CreatedAt: day2},
	} {
		if err := st.AppendLLMCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	// A run with recorded calls must not be counted a second time.
	runs := []*domain.AgentRun{{ID: covered, ProjectID: fx.projectID, TicketID: fx.ticketA, Role: domain.AgentRoleTicket, Model: "deepseek-chat", TokensIn: 14, TokensOut: 3, StartedAt: day1}}
	if early {
		runs = append(runs,
			&domain.AgentRun{ID: domain.NewID("arun"), ProjectID: fx.projectID, TicketID: fx.ticketA, Role: domain.AgentRoleTicket, Model: "qwen-plus", TokensIn: 5, TokensOut: 1, StartedAt: day1},
			&domain.AgentRun{ID: domain.NewID("arun"), ProjectID: fx.projectID, TicketID: fx.ticketB, Role: domain.AgentRoleTicket, Model: "qwen-plus", TokensIn: 50, TokensOut: 5, StartedAt: day2},
			&domain.AgentRun{ID: domain.NewID("arun"), ProjectID: fx.projectID, Role: domain.AgentRoleDispatcher, Model: "qwen-plus", TokensIn: 20, TokensOut: 2, StartedAt: day2},
		)
	}
	// No tokens and no calls: it adds nothing anywhere.
	runs = append(runs, &domain.AgentRun{ID: domain.NewID("arun"), ProjectID: fx.projectID, TicketID: fx.ticketB, Role: domain.AgentRoleTicket, Model: "mimo", StartedAt: day2})
	for _, r := range runs {
		if err := st.CreateAgentRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

var llmCallGroups = []LLMUsage{
	{Day: "2026-11-26", Model: "deepseek-chat", Role: "ticket", Calls: 1, TokensIn: 10, CachedTokensIn: 4, TokensOut: 2},
	{Day: "2026-11-26", Model: "qwen-plus", Role: "dispatcher", Calls: 1, TokensIn: 8, CachedTokensIn: 8, TokensOut: 3},
	{Day: "2026-11-27", Model: "deepseek-chat", Role: "curator", Calls: 1, TokensIn: 7, TokensOut: 1},
	{Day: "2026-11-27", Model: "deepseek-chat", Role: "ticket", Calls: 1, TokensIn: 4, TokensOut: 1},
}

// Runs recorded before llm_calls add tokens without calls.
var llmEarlyRunGroups = []LLMUsage{
	{Day: "2026-11-26", Model: "qwen-plus", Role: "ticket", TokensIn: 5, TokensOut: 1},
	{Day: "2026-11-27", Model: "qwen-plus", Role: "dispatcher", TokensIn: 20, TokensOut: 2},
	{Day: "2026-11-27", Model: "qwen-plus", Role: "ticket", TokensIn: 50, TokensOut: 5},
}

var llmTicketACalls = []LLMUsage{
	{Day: "2026-11-26", Model: "deepseek-chat", Role: "ticket", Calls: 1, TokensIn: 10, CachedTokensIn: 4, TokensOut: 2},
	{Day: "2026-11-27", Model: "deepseek-chat", Role: "ticket", Calls: 1, TokensIn: 4, TokensOut: 1},
}

// usageDelta is the system usage grouped by day, model and role.
type usageDelta map[usageKey]LLMUsage

// systemUsage snapshots the system usage. Tests may share one database, so a
// scenario is checked by what it adds, never by absolute numbers.
func systemUsage(t *testing.T, st Store) usageDelta {
	t.Helper()
	usage, err := st.SumLLMUsage(t.Context(), LLMUsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	out := make(usageDelta, len(usage))
	for _, u := range usage {
		out[usageKey{day: u.Day, model: u.Model, role: u.Role}] = u
	}
	return out
}

func checkUsageDelta(t *testing.T, before, after usageDelta, want []LLMUsage) {
	t.Helper()
	wanted := make(map[usageKey]bool, len(want))
	for _, w := range want {
		key := usageKey{day: w.Day, model: w.Model, role: w.Role}
		wanted[key] = true
		got, prev := after[key], before[key]
		got.Calls -= prev.Calls
		got.TokensIn -= prev.TokensIn
		got.CachedTokensIn -= prev.CachedTokensIn
		got.TokensOut -= prev.TokensOut
		if got != w {
			t.Fatalf("system delta for %s %s %s got %+v want %+v", w.Day, w.Model, w.Role, got, w)
		}
	}
	for key, u := range after {
		if _, known := before[key]; !known && !wanted[key] {
			t.Fatalf("unexpected system delta %+v", u)
		}
	}
}

// checkLLMUsageScenario asserts what the seeded usage adds to every usage view.
// early says whether st already reports the early runs.
func checkLLMUsageScenario(t *testing.T, st Store, fx llmUsageFixture, before usageDelta, early bool) {
	t.Helper()
	ctx := t.Context()
	groups := append([]LLMUsage{}, llmCallGroups...)
	ticketGroups := append([]LLMUsage{}, llmTicketACalls...)
	ticketA := TicketLLMUsage{TicketID: fx.ticketA, Calls: 2, TokensIn: 14, CachedTokensIn: 4, TokensOut: 3}
	want := map[string]TicketLLMUsage{fx.ticketA: ticketA}
	if early {
		groups = append(groups, llmEarlyRunGroups...)
		ticketGroups = []LLMUsage{llmTicketACalls[0], llmEarlyRunGroups[0], llmTicketACalls[1]}
		ticketA.TokensIn += 5
		ticketA.TokensOut++
		want[fx.ticketA] = ticketA
		want[fx.ticketB] = TicketLLMUsage{TicketID: fx.ticketB, TokensIn: 50, TokensOut: 5}
	}
	checkUsageDelta(t, before, systemUsage(t, st), groups)

	// The curator call carries the same ticket, but only the ticket agent counts on a ticket.
	ticket, err := st.SumLLMUsage(ctx, LLMUsageFilter{TicketID: fx.ticketA})
	if err != nil {
		t.Fatal(err)
	}
	checkLLMUsageList(t, "ticket", ticket, ticketGroups)

	byTicket, err := st.SumLLMUsageByTicket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]TicketLLMUsage, len(want))
	for _, u := range byTicket {
		if _, mine := want[u.TicketID]; mine {
			seen[u.TicketID] = u
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("by ticket seen %+v want %+v", seen, want)
	}
	for id, w := range want {
		if seen[id] != w {
			t.Fatalf("by ticket %s got %+v want %+v", id, seen[id], w)
		}
	}
}

func checkLLMUsageList(t *testing.T, name string, got, want []LLMUsage) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s usage got %+v want %+v", name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s usage[%d] got %+v want %+v", name, i, got[i], want[i])
		}
	}
}

func TestLLMUsage_MemoryCountsCallsAndEarlyRuns(t *testing.T) {
	st := NewMemoryStore()
	fx := seedLLMUsage(t, st, true)
	checkLLMUsageScenario(t, st, fx, usageDelta{}, true)
}

func TestLLMUsage_PostgresCountsCalls(t *testing.T) {
	pg := openTestPostgres(t)
	before := systemUsage(t, pg)
	fx := seedLLMUsage(t, pg, false)
	checkLLMUsageScenario(t, pg, fx, before, false)
}

// Calls recorded at the same time must each land in both rollups exactly once.
func TestLLMUsage_PostgresConcurrentCalls(t *testing.T) {
	pg := openTestPostgres(t)
	ctx := t.Context()
	before := systemUsage(t, pg)
	fx := llmUsageFixture{projectID: domain.NewID("prj"), ticketA: domain.NewID("tkt")}
	if err := pg.CreateProject(ctx, &domain.Project{ID: fx.projectID, Key: domain.NewID("TEST"), Status: "active"}); err != nil {
		t.Fatal(err)
	}
	const writers, perWriter = 16, 25
	total := int64(writers * perWriter)
	at := time.Date(2026, 11, 27, 2, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			for range perWriter {
				call := &domain.LLMCall{ID: domain.NewID("lcall"), ProjectID: fx.projectID, TicketID: fx.ticketA, Role: domain.AgentRoleTicket, Model: "m", TokensIn: 1000, CachedTokensIn: 100, TokensOut: 10, CreatedAt: at}
				if err := pg.AppendLLMCall(ctx, call); err != nil {
					t.Errorf("writer %d: %v", i, err)
					return
				}
			}
		})
	}
	wg.Wait()

	checkUsageDelta(t, before, systemUsage(t, pg), []LLMUsage{
		{Day: "2026-11-27", Model: "m", Role: "ticket", Calls: total, TokensIn: total * 1000, CachedTokensIn: total * 100, TokensOut: total * 10},
	})
	byTicket, err := pg.SumLLMUsageByTicket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range byTicket {
		if u.TicketID == fx.ticketA {
			found = true
			if u.Calls != total || u.TokensIn != total*1000 || u.CachedTokensIn != total*100 || u.TokensOut != total*10 {
				t.Fatalf("by ticket %+v", u)
			}
		}
	}
	if !found {
		t.Fatalf("ticket %s missing from %+v", fx.ticketA, byTicket)
	}
}

// openTestPostgres returns a store on the optional test database.
func openTestPostgres(t *testing.T) *PostgresStore {
	t.Helper()
	url := os.Getenv("MENDORA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MENDORA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("reapplying migrations: %v", err)
	}
	return st
}
