package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
)

// recordMemoryChanges writes 12 dispatcher changes for p1 plus one row each
// for another role and another project.
func recordMemoryChanges(t *testing.T, st Store, projectID string) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	record := func(id string, role domain.AgentRole, summary string, at time.Time) {
		t.Helper()
		change := &domain.AgentMemoryChange{
			ID: id, ProjectID: projectID, Role: role, GitCommit: id,
			Actor: "human:admin", Summary: summary, CreatedAt: at,
		}
		if err := st.RecordMemoryChange(ctx, change); err != nil {
			t.Fatal(err)
		}
	}
	record("other-role", domain.AgentRoleTicket, "other role", base)
	for i := 1; i <= 12; i++ {
		record(fmt.Sprintf("change-%02d", i), domain.AgentRoleDispatcher, fmt.Sprintf("change-%02d", i), base.Add(time.Duration(i)*time.Minute))
	}
}

func TestMemoryChanges_PageThroughNewestFirst(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	if err := st.CreateProject(ctx, &domain.Project{ID: "p2", Key: "OTHER"}); err != nil {
		t.Fatal(err)
	}
	recordMemoryChanges(t, st, "p2")
	recordMemoryChanges(t, st, "p1")

	// The first page holds the 12 dispatcher changes of p1, newest first.
	page, err := st.ListMemoryChanges(ctx, "p1", domain.AgentRoleDispatcher, 10, 0)
	if err != nil || len(page) != 10 || page[0].Summary != "change-12" || page[9].Summary != "change-03" {
		t.Fatalf("first page = %+v, err = %v", page, err)
	}
	// The next page returns what is left.
	page, err = st.ListMemoryChanges(ctx, "p1", domain.AgentRoleDispatcher, 10, 10)
	if err != nil || len(page) != 2 || page[0].Summary != "change-02" || page[1].Summary != "change-01" {
		t.Fatalf("second page = %+v, err = %v", page, err)
	}
	total, err := st.CountMemoryChanges(ctx, "p1", domain.AgentRoleDispatcher)
	if err != nil || total != 12 {
		t.Fatalf("total = %d, err = %v", total, err)
	}
	// An empty role covers every role of the project; the ticket row is the oldest.
	all, err := st.ListMemoryChanges(ctx, "p1", "", 100, 0)
	if err != nil || len(all) != 13 || all[0].Summary != "change-12" || all[12].Summary != "other role" {
		t.Fatalf("all roles = %+v, err = %v", all, err)
	}
	// A page with no rows is empty rather than nil, so it serialises as [].
	if empty, err := st.ListMemoryChanges(ctx, "p1", domain.AgentRoleCurator, 10, 0); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty page = %#v, err = %v", empty, err)
	}
}

func TestMemoryChanges_LastReflectionAt(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 3, 1, 0, 0, time.UTC)

	got, err := st.LastMemoryReflectionAt(ctx, "p1", domain.AgentRoleTicket)
	if err != nil || !got.IsZero() {
		t.Fatalf("expected zero time before any reflection, got %v, err=%v", got, err)
	}

	records := []*domain.AgentMemoryChange{
		{ID: "m1", ProjectID: "p1", Role: domain.AgentRoleTicket, GitCommit: "c1", Actor: "system", Summary: "init", CreatedAt: base},
		{ID: "m2", ProjectID: "p1", Role: domain.AgentRoleTicket, GitCommit: "c2", Actor: "reflection", Summary: "r1", CreatedAt: base.Add(2 * time.Hour)},
		{ID: "m3", ProjectID: "p1", Role: domain.AgentRoleTicket, GitCommit: "c3", Actor: "reflection", Summary: "r0-out-of-order", CreatedAt: base.Add(time.Hour)},
		{ID: "m4", ProjectID: "p1", Role: domain.AgentRoleTicket, GitCommit: "c4", Actor: "human:admin", Summary: "human edit", CreatedAt: base.Add(5 * time.Hour)},
		{ID: "m5", ProjectID: "p1", Role: domain.AgentRoleDispatcher, GitCommit: "c5", Actor: "reflection", Summary: "other role", CreatedAt: base.Add(6 * time.Hour)},
		{ID: "m6", ProjectID: "p2", Role: domain.AgentRoleTicket, GitCommit: "c6", Actor: "reflection", Summary: "other project", CreatedAt: base.Add(7 * time.Hour)},
	}
	for _, r := range records {
		if err := st.RecordMemoryChange(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	got, err = st.LastMemoryReflectionAt(ctx, "p1", domain.AgentRoleTicket)
	want := base.Add(2 * time.Hour)
	if err != nil || !got.Equal(want) {
		t.Fatalf("LastMemoryReflectionAt = %v, want %v, err=%v", got, want, err)
	}

	gotCurator, err := st.LastMemoryReflectionAt(ctx, "p1", domain.AgentRoleCurator)
	if err != nil || !gotCurator.IsZero() {
		t.Fatalf("expected zero time for unreflected role, got %v, err=%v", gotCurator, err)
	}
}

func TestMemoryChanges_PostgresPages(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	st, err := NewPostgresStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	project := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("mchg"), Name: "记忆变更", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	recordMemoryChanges(t, st, project.ID)

	page, err := st.ListMemoryChanges(ctx, project.ID, domain.AgentRoleDispatcher, 10, 0)
	if err != nil || len(page) != 10 || page[0].Summary != "change-12" || page[9].Summary != "change-03" {
		t.Fatalf("first page = %+v, err = %v", page, err)
	}
	page, err = st.ListMemoryChanges(ctx, project.ID, domain.AgentRoleDispatcher, 10, 10)
	if err != nil || len(page) != 2 || page[0].Summary != "change-02" || page[1].Summary != "change-01" {
		t.Fatalf("second page = %+v, err = %v", page, err)
	}
	total, err := st.CountMemoryChanges(ctx, project.ID, domain.AgentRoleDispatcher)
	if err != nil || total != 12 {
		t.Fatalf("total = %d, err = %v", total, err)
	}
	if empty, err := st.ListMemoryChanges(ctx, project.ID, domain.AgentRoleCurator, 10, 0); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty page = %#v, err = %v", empty, err)
	}

	got, err := st.LastMemoryReflectionAt(ctx, project.ID, domain.AgentRoleDispatcher)
	if err != nil || !got.IsZero() {
		t.Fatalf("expected zero time before reflection, got %v, err=%v", got, err)
	}
	reflectAt := now.Add(time.Hour).Truncate(time.Microsecond)
	if err := st.RecordMemoryChange(ctx, &domain.AgentMemoryChange{
		ID: domain.NewID("mchg"), ProjectID: project.ID, Role: domain.AgentRoleDispatcher,
		GitCommit: "r1", Actor: "reflection", Summary: "reflect", CreatedAt: reflectAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMemoryChange(ctx, &domain.AgentMemoryChange{
		ID: domain.NewID("mchg"), ProjectID: project.ID, Role: domain.AgentRoleDispatcher,
		GitCommit: "h1", Actor: "human:admin", Summary: "human", CreatedAt: reflectAt.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.LastMemoryReflectionAt(ctx, project.ID, domain.AgentRoleDispatcher)
	if err != nil || !got.Equal(reflectAt) {
		t.Fatalf("LastMemoryReflectionAt = %v, want %v, err=%v", got, reflectAt, err)
	}
}
