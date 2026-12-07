package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestReleaseReviewState_MemoryRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Now().UTC()

	prj := &domain.Project{ID: "p1", Key: "ERP", Name: "ERP", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	if _, err := st.GetReleaseReviewState(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound before first save, got %v", err)
	}

	first := &domain.ReleaseReviewState{
		ProjectID: "p1",
		RepoStates: []domain.RepoBranchState{
			{RepoName: "backend", Branch: "main", Commit: "abc1234", Tags: []string{"v1.0.0"}},
		},
		LastRunID: "arun_1",
		Summary:   "initial check",
		CheckedAt: now,
	}
	if err := st.SaveReleaseReviewState(ctx, first); err != nil {
		t.Fatal(err)
	}
	// Mutate caller slice after save to verify store deep-copy isolation.
	first.RepoStates[0].Tags[0] = "tampered"

	got, err := st.GetReleaseReviewState(ctx, "p1")
	if err != nil {
		t.Fatalf("GetReleaseReviewState failed: %v", err)
	}
	if len(got.RepoStates) != 1 || len(got.RepoStates[0].Tags) != 1 || got.RepoStates[0].Tags[0] != "v1.0.0" {
		t.Fatalf("unexpected RepoStates: %+v", got.RepoStates)
	}

	got.RepoStates[0].Tags[0] = "mutated"
	again, err := st.GetReleaseReviewState(ctx, "p1")
	if err != nil || again.RepoStates[0].Tags[0] != "v1.0.0" {
		t.Fatalf("expected stored tags isolated from caller mutation, got %+v err=%v", again, err)
	}

	updated := &domain.ReleaseReviewState{
		ProjectID: "p1",
		RepoStates: []domain.RepoBranchState{
			{RepoName: "backend", Branch: "release", Commit: "def5678", Tags: []string{"v1.0.0", "v1.1.0"}},
		},
		LastRunID: "arun_2",
		Summary:   "updated check",
		CheckedAt: now.Add(time.Hour),
	}
	if err := st.SaveReleaseReviewState(ctx, updated); err != nil {
		t.Fatal(err)
	}
	got2, err := st.GetReleaseReviewState(ctx, "p1")
	if err != nil || got2.LastRunID != "arun_2" || got2.RepoStates[0].Commit != "def5678" {
		t.Fatalf("unexpected updated state: %+v err=%v", got2, err)
	}

	if err := st.DeleteProject(ctx, "p1", "ERP/ERP"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetReleaseReviewState(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after project delete, got %v", err)
	}
}

func TestReleaseReviewState_PostgresRoundTrip(t *testing.T) {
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

	now := time.Now().UTC().Truncate(time.Microsecond)
	project := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("rel"), Name: "发版复核", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetReleaseReviewState(ctx, project.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	state := &domain.ReleaseReviewState{
		ProjectID: project.ID,
		RepoStates: []domain.RepoBranchState{
			{RepoName: "backend", Branch: "prod", Commit: "11112222", Tags: []string{"v1.0.0"}},
		},
		LastRunID: "arun_pg1",
		Summary:   "pg check",
		CheckedAt: now,
	}
	if err := st.SaveReleaseReviewState(ctx, state); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetReleaseReviewState(ctx, project.ID)
	if err != nil || got.LastRunID != "arun_pg1" || len(got.RepoStates) != 1 || got.RepoStates[0].Commit != "11112222" {
		t.Fatalf("unexpected state: %+v err=%v", got, err)
	}

	state.RepoStates[0].Commit = "33334444"
	state.RepoStates[0].Tags = []string{"v1.0.0", "v1.1.0"}
	state.LastRunID = "arun_pg2"
	if err := st.SaveReleaseReviewState(ctx, state); err != nil {
		t.Fatal(err)
	}
	got2, err := st.GetReleaseReviewState(ctx, project.ID)
	if err != nil || got2.LastRunID != "arun_pg2" || len(got2.RepoStates[0].Tags) != 2 {
		t.Fatalf("unexpected overwritten state: %+v err=%v", got2, err)
	}
}
