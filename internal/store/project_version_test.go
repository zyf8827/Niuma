package store

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestProjectVersions_Memory(t *testing.T) {
	checkProjectVersions(t, NewMemoryStore())
}

func TestProjectVersions_Postgres(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("reapplying migrations: %v", err)
	}
	checkProjectVersions(t, st)
}

// Versions list newest first, the version number is unique in a project, the refs and the review of a
// version are saved apart from each other, one version of a project is current at a time, and a deleted
// version is gone.
func checkProjectVersions(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	prj := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("vr"), Name: "版本迭代", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first := &domain.ProjectVersion{
		ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v2.5.1", CreatedBy: "admin", CreatedAt: now, IsCurrent: true,
		RepoRefs: []domain.ProjectVersionRepo{{RepoID: "r1", RepoName: "backend", Ref: "main", Commit: "abc1234def5678"}},
	}
	second := &domain.ProjectVersion{
		ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v2.5.2", CreatedBy: "admin", CreatedAt: now.Add(time.Minute),
		ReviewStatus: domain.ProjectVersionReviewPending,
		RepoRefs:     []domain.ProjectVersionRepo{{RepoID: "r1", RepoName: "backend", Ref: "v2.5.2", Commit: "def5678abc12345", FromCommit: "abc1234def5678", CommitCount: 7}},
	}
	for _, v := range []*domain.ProjectVersion{first, second} {
		if err := st.CreateProjectVersion(ctx, v); err != nil {
			t.Fatal(err)
		}
	}

	versions, err := st.ListProjectVersions(ctx, prj.ID)
	if err != nil || len(versions) != 2 || versions[0].ID != second.ID || versions[1].ID != first.ID {
		t.Fatalf("ListProjectVersions = %+v, err=%v; want %s then %s", versions, err, second.ID, first.ID)
	}
	if got := versions[1].RepoRefs; len(got) != 1 || got[0].Ref != "main" || got[0].Commit != "abc1234def5678" {
		t.Fatalf("first version repo refs = %+v", got)
	}
	if versions[0].ReviewStatus != domain.ProjectVersionReviewPending || versions[1].ReviewItems == nil {
		t.Fatalf("review fields did not round-trip: %+v / %+v", versions[0], versions[1])
	}
	// One version reads back on its own, and only from its own project.
	if got, err := st.GetProjectVersion(ctx, prj.ID, second.ID); err != nil || got.Version != "v2.5.2" || got.RepoRefs[0].CommitCount != 7 {
		t.Fatalf("GetProjectVersion = %+v, err=%v", got, err)
	}
	if _, err := st.GetProjectVersion(ctx, "other", second.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProjectVersion from another project: %v; want ErrNotFound", err)
	}
	if _, err := st.GetProjectVersion(ctx, prj.ID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProjectVersion of a missing version: %v; want ErrNotFound", err)
	}

	// A version number cannot repeat, and another project's versions stay out of the listing.
	if err := st.CreateProjectVersion(ctx, &domain.ProjectVersion{ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v2.5.2"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a repeated version number: %v; want ErrConflict", err)
	}
	if err := st.CreateProjectVersion(ctx, &domain.ProjectVersion{ID: domain.NewID("ver"), ProjectID: "missing", Version: "v3"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a version of a missing project: %v; want ErrNotFound", err)
	}
	if err := st.CreateProjectVersion(ctx, &domain.ProjectVersion{ID: "x", ProjectID: prj.ID, Version: ""}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("a version without a number: %v; want ErrInvalidInput", err)
	}

	// PostgreSQL keeps timestamps to the microsecond, so the time that comes back is compared at that
	// precision.
	reviewedAt := now.Add(2 * time.Minute).Truncate(time.Microsecond)
	second.ReviewStatus = domain.ProjectVersionReviewCompleted
	second.ReviewRunID = "arun_1"
	second.Summary = "导出超时已在 2.5.2 修复"
	second.ReviewedAt = &reviewedAt
	second.ReviewItems = []domain.ProjectVersionReviewItem{{
		Kind: domain.ProjectVersionTargetKB, Target: "known-issues/open-export.md", Verdict: domain.ProjectVersionVerdictUpdated,
		Reason: "状态与修复版本已更新", Evidence: []string{"def5678"}, Ref: "a1b2c3",
	}}
	if err := st.UpdateProjectVersionReview(ctx, second); err != nil {
		t.Fatal(err)
	}
	versions, err = st.ListProjectVersions(ctx, prj.ID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("ListProjectVersions after the review = %+v, err=%v", versions, err)
	}
	got := versions[0]
	if got.ReviewStatus != domain.ProjectVersionReviewCompleted || got.ReviewRunID != "arun_1" || got.ReviewedAt == nil || !got.ReviewedAt.Equal(reviewedAt) {
		t.Fatalf("review did not save: %+v", got)
	}
	if got.Version != "v2.5.2" || len(got.RepoRefs) != 1 || got.RepoRefs[0].CommitCount != 7 {
		t.Fatalf("a review update changed the version itself: %+v", got)
	}
	if len(got.ReviewItems) != 1 || got.ReviewItems[0].Target != "known-issues/open-export.md" || !slices.Equal(got.ReviewItems[0].Evidence, []string{"def5678"}) {
		t.Fatalf("review items = %+v", got.ReviewItems)
	}
	// What a caller holds must not change the stored review.
	got.ReviewItems[0].Evidence[0] = "tampered"
	versions, err = st.ListProjectVersions(ctx, prj.ID)
	if err != nil || versions[0].ReviewItems[0].Evidence[0] != "def5678" {
		t.Fatalf("a returned item shares memory with the store: %+v, err=%v", versions, err)
	}
	if err := st.UpdateProjectVersionReview(ctx, &domain.ProjectVersion{ID: "missing", ProjectID: prj.ID, ReviewStatus: domain.ProjectVersionReviewCompleted}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reviewing a missing version: %v; want ErrNotFound", err)
	}

	// Which version is current moves on its own, and only one version of a project is current at a time.
	if versions[0].IsCurrent || !versions[1].IsCurrent {
		t.Fatalf("current version after the review update = %v / %v; want only the first", versions[0].IsCurrent, versions[1].IsCurrent)
	}
	if err := st.SetCurrentProjectVersion(ctx, prj.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurrentProjectVersion(ctx, prj.ID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("making a missing version current: %v; want ErrNotFound", err)
	}
	third := &domain.ProjectVersion{
		ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v2.5.3", IsCurrent: true, CreatedAt: now.Add(2 * time.Minute),
		ReviewStatus: domain.ProjectVersionReviewPending,
	}
	if err := st.CreateProjectVersion(ctx, third); err != nil {
		t.Fatal(err)
	}
	versions, err = st.ListProjectVersions(ctx, prj.ID)
	if err != nil || len(versions) != 3 {
		t.Fatalf("ListProjectVersions with three versions = %+v, err=%v", versions, err)
	}
	for i, want := range []bool{true, false, false} {
		if versions[i].IsCurrent != want {
			t.Fatalf("version %s is current=%v after a current version was created; want %v (only the new one)", versions[i].Version, versions[i].IsCurrent, want)
		}
	}
	// Where the repositories stand is saved apart from the review.
	third.RepoRefs = []domain.ProjectVersionRepo{{RepoID: "r1", RepoName: "backend", Ref: "v2.5.3", Commit: "fff0000fff0000"}}
	if err := st.UpdateProjectVersionRefs(ctx, third); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetProjectVersion(ctx, prj.ID, third.ID); err != nil || got.RepoRefs[0].Ref != "v2.5.3" || got.ReviewStatus != domain.ProjectVersionReviewPending {
		t.Fatalf("version after its refs were saved = %+v, err=%v; want the new ref and the review untouched", got, err)
	}

	// The current version being deleted hands over to the newest one left.
	if err := st.DeleteProjectVersion(ctx, prj.ID, third.ID); err != nil {
		t.Fatal(err)
	}
	if versions, err = st.ListProjectVersions(ctx, prj.ID); err != nil || len(versions) != 2 || !versions[0].IsCurrent {
		t.Fatalf("ListProjectVersions after the delete = %+v, err=%v; want %s current", versions, err, second.ID)
	}
	if err := st.DeleteProjectVersion(ctx, prj.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if versions, err := st.ListProjectVersions(ctx, prj.ID); err != nil || len(versions) != 1 || versions[0].ID != first.ID || !versions[0].IsCurrent {
		t.Fatalf("ListProjectVersions after the delete = %+v, err=%v; want only %s, current", versions, err, first.ID)
	}
	if err := st.DeleteProjectVersion(ctx, prj.ID, second.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting twice: %v; want ErrNotFound", err)
	}
}

func TestFailInterruptedRuns_FailsInFlightVersionReviews(t *testing.T) {
	ctx := t.Context()
	st := NewMemoryStore()
	prj := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("vr"), Name: "版本迭代", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	statuses := []domain.ProjectVersionReviewStatus{
		domain.ProjectVersionReviewPending,
		domain.ProjectVersionReviewRunning,
		domain.ProjectVersionReviewCompleted,
		domain.ProjectVersionReviewFailed,
		domain.ProjectVersionReviewSkipped,
	}
	for _, status := range statuses {
		v := &domain.ProjectVersion{
			ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v1." + string(status), ReviewStatus: status,
			CreatedAt: time.Now().UTC(),
		}
		if err := st.CreateProjectVersion(ctx, v); err != nil {
			t.Fatal(err)
		}
	}

	recovered, err := st.FailInterruptedRuns(ctx, "服务重启导致任务中断，请重新发起")
	if err != nil || recovered != 2 {
		t.Fatalf("FailInterruptedRuns = %d, %v; want the two in-flight reviews", recovered, err)
	}
	versions, err := st.ListProjectVersions(ctx, prj.ID)
	if err != nil || len(versions) != len(statuses) {
		t.Fatalf("ListProjectVersions = %+v, err=%v", versions, err)
	}
	for _, v := range versions {
		switch v.Version {
		case "v1." + string(domain.ProjectVersionReviewPending), "v1." + string(domain.ProjectVersionReviewRunning):
			if v.ReviewStatus != domain.ProjectVersionReviewFailed || v.ReviewError != "服务重启导致任务中断，请重新发起" || v.ReviewedAt == nil {
				t.Fatalf("in-flight review %s after a restart = %+v, want failed with the reason", v.Version, v)
			}
		default:
			if v.ReviewStatus != domain.ProjectVersionReviewStatus(v.Version[3:]) || v.ReviewError != "" {
				t.Fatalf("finished review %s changed by the restart: %+v", v.Version, v)
			}
		}
	}
}

func TestProjectRepos_FollowTheCurrentVersion_Memory(t *testing.T) {
	checkReposFollowCurrentVersion(t, NewMemoryStore())
}

func TestProjectRepos_FollowTheCurrentVersion_Postgres(t *testing.T) {
	url := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("reapplying migrations: %v", err)
	}
	checkReposFollowCurrentVersion(t, st)
}

// A repository's default branch is the ref the current version holds for it. It follows a change of the
// current version and a change of the ref, stays on the repository's own branch while no version is current
// or the current version does not list it, and is what the repositories keep once no version is left.
func checkReposFollowCurrentVersion(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	prj := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("vf"), Name: "版本与分支", Status: "active"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	backend := &domain.ProjectRepo{ID: domain.NewID("repo"), ProjectID: prj.ID, Name: "backend", URL: "https://git.example.com/backend.git", ProdBranch: "main", CreatedAt: now, UpdatedAt: now}
	frontend := &domain.ProjectRepo{ID: domain.NewID("repo"), ProjectID: prj.ID, Name: "frontend", URL: "https://git.example.com/frontend.git", ProdBranch: "develop", CreatedAt: now, UpdatedAt: now}
	for _, r := range []*domain.ProjectRepo{backend, frontend} {
		if err := st.CreateProjectRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	branchOf := func(repoID string) string {
		t.Helper()
		r, err := st.GetProjectRepo(ctx, prj.ID, repoID)
		if err != nil {
			t.Fatal(err)
		}
		return r.ProdBranch
	}
	listedBranches := func() map[string]string {
		t.Helper()
		repos, err := st.ListProjectRepos(ctx, prj.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range repos {
			out[r.Name] = r.ProdBranch
		}
		return out
	}
	assertBranches := func(backendBranch, frontendBranch string) {
		t.Helper()
		if got := branchOf(backend.ID); got != backendBranch {
			t.Fatalf("backend default branch = %q, want %q", got, backendBranch)
		}
		if got := listedBranches(); got["backend"] != backendBranch || got["frontend"] != frontendBranch {
			t.Fatalf("listed default branches = %v, want backend %q and frontend %q", got, backendBranch, frontendBranch)
		}
	}

	assertBranches("main", "develop")

	// The first version is current, and holds both repositories.
	first := &domain.ProjectVersion{
		ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v1", IsCurrent: true, CreatedAt: now,
		RepoRefs: []domain.ProjectVersionRepo{
			{RepoID: backend.ID, RepoName: "backend", Ref: "release/1.0", Commit: "aaa1111aaa1111"},
			{RepoID: frontend.ID, RepoName: "frontend", Ref: "release/1.0", Commit: "bbb2222bbb2222"},
		},
	}
	if err := st.CreateProjectVersion(ctx, first); err != nil {
		t.Fatal(err)
	}
	assertBranches("release/1.0", "release/1.0")

	// A later version that is not current leaves the repositories where they are.
	second := &domain.ProjectVersion{
		ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v2", CreatedAt: now.Add(time.Minute),
		RepoRefs: []domain.ProjectVersionRepo{{RepoID: backend.ID, RepoName: "backend", Ref: "v2.0.0", Commit: "ccc3333ccc3333"}},
	}
	if err := st.CreateProjectVersion(ctx, second); err != nil {
		t.Fatal(err)
	}
	assertBranches("release/1.0", "release/1.0")

	// Making it current moves the repository it lists; the one it leaves out keeps its own branch.
	if err := st.SetCurrentProjectVersion(ctx, prj.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	assertBranches("v2.0.0", "develop")

	// A repository added while a version is current reads that version's ref for it as soon as it has one.
	third := &domain.ProjectVersion{ID: domain.NewID("ver"), ProjectID: prj.ID, Version: "v3", CreatedAt: now.Add(2 * time.Minute)}
	if err := st.CreateProjectVersion(ctx, third); err != nil {
		t.Fatal(err)
	}
	second.RepoRefs = append(second.RepoRefs, domain.ProjectVersionRepo{RepoID: frontend.ID, RepoName: "frontend", Ref: "v2.0.0", Commit: "ddd4444ddd4444"})
	if err := st.UpdateProjectVersionRefs(ctx, second); err != nil {
		t.Fatal(err)
	}
	assertBranches("v2.0.0", "v2.0.0")
	// Saving the review of a version leaves where its repositories stand alone.
	second.ReviewStatus = domain.ProjectVersionReviewCompleted
	second.RepoRefs[0].Ref = "changed-with-the-review"
	if err := st.UpdateProjectVersionReview(ctx, second); err != nil {
		t.Fatal(err)
	}
	assertBranches("v2.0.0", "v2.0.0")

	// Deleting the current version hands over to the newest one left, and the repositories follow it.
	if err := st.DeleteProjectVersion(ctx, prj.ID, third.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProjectVersion(ctx, prj.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	assertBranches("release/1.0", "release/1.0")

	// With no version left the repositories keep the branches they had, instead of going back to their own.
	if err := st.DeleteProjectVersion(ctx, prj.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	assertBranches("release/1.0", "release/1.0")
}
