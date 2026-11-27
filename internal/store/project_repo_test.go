package store

import (
	"errors"
	"os"
	"testing"
	"time"

	"mendora/internal/domain"
)

func TestProjectRepoSync_Memory(t *testing.T) {
	checkProjectRepoSync(t, NewMemoryStore())
}

func TestProjectRepoSync_Postgres(t *testing.T) {
	url := os.Getenv("MENDORA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MENDORA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("reapplying migrations: %v", err)
	}
	checkProjectRepoSync(t, st)
}

// A failed sync keeps the last successful time, a successful one clears the error, and
// editing the configuration leaves both untouched.
func checkProjectRepoSync(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	prj := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("rs"), Name: "仓库同步", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	repo := &domain.ProjectRepo{
		ID: domain.NewID("repo"), ProjectID: prj.ID, Name: "backend", URL: "/tmp/backend.git",
		ProdBranch: "main", AuthType: domain.RepoAuthNone, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateProjectRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}

	if err := st.RecordProjectRepoSync(ctx, prj.ID, repo.ID, time.Time{}, "clone failed"); err != nil {
		t.Fatal(err)
	}
	failed, err := st.GetProjectRepo(ctx, prj.ID, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.LastSyncedAt != nil || failed.LastSyncError != "clone failed" {
		t.Fatalf("first sync failed = %+v, want no time and the error", failed)
	}

	syncedAt := time.Now().UTC().Truncate(time.Microsecond)
	if err := st.RecordProjectRepoSync(ctx, prj.ID, repo.ID, syncedAt, ""); err != nil {
		t.Fatal(err)
	}
	synced, err := st.GetProjectRepo(ctx, prj.ID, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if synced.LastSyncedAt == nil || !synced.LastSyncedAt.Equal(syncedAt) || synced.LastSyncError != "" {
		t.Fatalf("successful sync = %+v, want time %s and no error", synced, syncedAt)
	}

	if err := st.RecordProjectRepoSync(ctx, prj.ID, repo.ID, time.Time{}, "fetch failed"); err != nil {
		t.Fatal(err)
	}
	regressed, err := st.GetProjectRepo(ctx, prj.ID, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if regressed.LastSyncedAt == nil || !regressed.LastSyncedAt.Equal(syncedAt) || regressed.LastSyncError != "fetch failed" {
		t.Fatalf("sync after failure = %+v, want kept time %s and the new error", regressed, syncedAt)
	}

	regressed.Description = "订单服务"
	regressed.UpdatedAt = time.Now().UTC()
	if err := st.UpdateProjectRepo(ctx, regressed); err != nil {
		t.Fatal(err)
	}
	edited, err := st.GetProjectRepo(ctx, prj.ID, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if edited.Description != "订单服务" || edited.LastSyncedAt == nil || !edited.LastSyncedAt.Equal(syncedAt) || edited.LastSyncError != "fetch failed" {
		t.Fatalf("repo after config edit = %+v, want new description with kept sync state", edited)
	}

	items, err := st.ListProjectRepos(ctx, prj.ID)
	if err != nil || len(items) != 1 || items[0].LastSyncedAt == nil || !items[0].LastSyncedAt.Equal(syncedAt) {
		t.Fatalf("ListProjectRepos = %+v, %v; want one repo with sync time %s", items, err, syncedAt)
	}

	if err := st.RecordProjectRepoSync(ctx, prj.ID, "repo_missing", time.Time{}, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recording sync of an unknown repo = %v, want ErrNotFound", err)
	}
}
