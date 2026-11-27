package api

import (
	"context"
	"time"

	"mendora/internal/domain"
	"mendora/internal/repo"
	"mendora/internal/store"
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

// CleanupClosedWorktrees removes detached worktrees for tickets closed longer than the configured retention days.
func (s *Server) CleanupClosedWorktrees(ctx context.Context) error {
	if s.repos == nil {
		return nil
	}
	s.cfgMu.RLock()
	keepDays := s.cfg.Sandbox.ContainerKeepDaysOnClose
	s.cfgMu.RUnlock()
	if keepDays <= 0 {
		keepDays = 7
	}
	cutoff := time.Now().UTC().Add(-time.Duration(keepDays) * 24 * time.Hour)

	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return err
	}
	projKeys := make(map[string]string, len(projects))
	for _, p := range projects {
		projKeys[p.ID] = p.Key
	}

	closed, err := s.store.ListTickets(ctx, store.TicketFilter{Status: domain.TicketStatusClosed})
	if err != nil {
		return err
	}
	for _, tk := range closed {
		if tk.ClosedAt == nil || tk.ClosedAt.After(cutoff) || len(tk.RepoSnapshots) == 0 {
			continue
		}
		key := projKeys[tk.ProjectID]
		if key == "" {
			continue
		}
		for _, snap := range tk.RepoSnapshots {
			_ = s.repos.RemoveWorktree(ctx, key, tk.Number, snap.RepoName)
		}
	}
	return nil
}
