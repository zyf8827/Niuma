package api

import (
	"context"
	"strings"
	"time"

	"niuma/internal/domain"
	"niuma/internal/repo"
)

func toRepoConfig(r *domain.ProjectRepo) repo.Config {
	return repo.Config{
		ID:          r.ID,
		ProjectID:   r.ProjectID,
		Name:        r.Name,
		Description: r.Description,
		URL:         r.URL,
		ProdBranch:  r.ProdBranch,
		AuthType:    string(r.AuthType),
		Username:    r.Username,
		Secret:      r.Secret,
	}
}

func (s *Server) snapshotProjectRepos(ctx context.Context, prj *domain.Project) []domain.RepoSnapshot {
	if s.repos == nil || prj == nil {
		return nil
	}
	repos, err := s.store.ListProjectRepos(ctx, prj.ID)
	if err != nil {
		s.logger.Warn("list project repos for snapshot failed", "project_id", prj.ID, "error", err)
		return nil
	}
	if len(repos) == 0 {
		return nil
	}
	snapshots := make([]domain.RepoSnapshot, 0, len(repos))
	for _, r := range repos {
		syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		sha, err := s.repos.Snapshot(syncCtx, prj.Key, toRepoConfig(r))
		cancel()
		if err != nil {
			s.logger.Warn("read local repo mirror for ticket snapshot failed",
				"project_id", prj.ID, "repo", r.Name, "error", err)
			continue
		}
		branch := r.ProdBranch
		if branch == "" {
			branch = "main"
		}
		snapshots = append(snapshots, domain.RepoSnapshot{
			RepoName:  r.Name,
			Branch:    branch,
			CommitSHA: sha,
			TakenAt:   time.Now().UTC(),
		})
	}
	return snapshots
}

// SyncAllProjectRepos periodically syncs bare git mirrors for all configured project repositories.
func (s *Server) SyncAllProjectRepos(ctx context.Context) error {
	if s.repos == nil {
		return nil
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, prj := range projects {
		repos, err := s.store.ListProjectRepos(ctx, prj.ID)
		if err != nil {
			s.logger.Warn("list project repos failed", "project_id", prj.ID, "error", err)
			continue
		}
		for _, r := range repos {
			s.syncConfiguredRepo(ctx, prj.Key, prj.ID, r.ID)
		}
	}
	return nil
}

// Refresh the configuration after acquiring the sync slot so queued work uses the latest settings.
func (s *Server) syncConfiguredRepo(ctx context.Context, projectKey, projectID, repoID string) {
	if s.repos == nil {
		return
	}
	s.repoSyncMu.Lock()
	defer s.repoSyncMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	r, err := s.store.GetProjectRepo(ctx, projectID, repoID)
	if err != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	syncedAt, syncErr := time.Now().UTC(), ""
	if _, err := s.repos.SyncMirror(syncCtx, projectKey, toRepoConfig(r)); err != nil {
		s.logger.Warn("repo mirror sync failed", "project_id", projectID, "repo", r.Name, "error", err)
		syncedAt, syncErr = time.Time{}, clipRunes(repo.RedactGitError(err, toRepoConfig(r)), 300)
	}
	if markErr := s.store.RecordProjectRepoSync(ctx, projectID, repoID, syncedAt, syncErr); markErr != nil {
		s.logger.Warn("record repo sync failed", "project_id", projectID, "repo", r.Name, "error", markErr)
	}
}

// PruneWorktrees removes shared worktrees whose repository is no longer configured, including the
// per-ticket worktrees left by earlier versions. Nothing is deleted unless the live set could be read.
func (s *Server) PruneWorktrees(ctx context.Context) error {
	if s.repos == nil {
		return nil
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return err
	}
	// A project key absent from the map keeps every worktree under it: an unreadable repo list must not delete code.
	live := make(map[string]map[string]bool, len(projects))
	for _, prj := range projects {
		repos, err := s.store.ListProjectRepos(ctx, prj.ID)
		if err != nil {
			s.logger.Warn("list project repos for worktree cleanup failed", "project_id", prj.ID, "error", err)
			continue
		}
		names := make(map[string]bool, len(repos))
		for _, r := range repos {
			names[r.Name] = true
		}
		live[strings.ToUpper(prj.Key)] = names
	}
	return s.repos.PruneWorktrees(ctx, func(projectKey, repoName string) bool {
		names, known := live[projectKey]
		return !known || names[repoName]
	})
}
