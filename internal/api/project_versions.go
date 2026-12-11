package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/agents/curator"
	"niuma/internal/auth"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
)

// versionPromptCommits is how many commits of one repository go into a review's opening prompt.
const versionPromptCommits = 150

// versionReviewTimeout bounds one review; the runner has its own, shorter step, token and time budget.
const versionReviewTimeout = 25 * time.Minute

var (
	errVersionRepoNotFound = errors.New("代码仓库不存在")
	errVersionRefBlank     = errors.New("请为每个纳入版本的仓库选择版本引用")
	errVersionRefNotFound  = errors.New("找不到版本引用")
)

type projectVersionRepoPick struct {
	RepoID string `json:"repo_id"`
	Ref    string `json:"ref"`
}

type projectVersionPayload struct {
	Version string                   `json:"version"`
	Repos   []projectVersionRepoPick `json:"repos"`
}

func (s *Server) handleListProjectVersions(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	items, err := s.store.ListProjectVersions(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取版本列表")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleCreateProjectVersion records the next version of a project and starts the review of what it
// changed. The version number has to be greater than the current one: going back is not supported.
func (s *Server) handleCreateProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := chi.URLParam(r, "id")
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	var body projectVersionPayload
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "版本信息格式有误")
		return
	}
	version := strings.TrimSpace(body.Version)
	if domain.ValidateVersion(version) != nil {
		writeErr(w, http.StatusBadRequest, "版本号格式有误，请使用 2.5.1 或 v2.5.1 这样的点分数字")
		return
	}
	previous, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取版本列表")
		return
	}
	// Versions only grow, so the newest record is the current one.
	var baseline *domain.ProjectVersion
	if len(previous) > 0 {
		baseline = previous[0]
		if c, err := domain.CompareVersion(version, baseline.Version); err != nil || c <= 0 {
			writeErr(w, http.StatusBadRequest, "新版本号必须大于当前版本 "+baseline.Version+"，暂不支持回退")
			return
		}
	}

	refs, err := s.resolveProjectVersionRefs(ctx, prj, body.Repos, baseline)
	if err != nil {
		switch {
		case errors.Is(err, errVersionRepoNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errVersionRefBlank), errors.Is(err, errVersionRefNotFound):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			s.logger.Error("resolve project version refs failed", "project_id", projectID, "error", err)
			writeErr(w, http.StatusInternalServerError, "无法解析各仓库的版本引用")
		}
		return
	}

	now := time.Now().UTC()
	created := &domain.ProjectVersion{
		ID:           domain.NewID("ver"),
		ProjectID:    projectID,
		Version:      version,
		RepoRefs:     refs,
		ReviewStatus: domain.ProjectVersionReviewPending,
		ReviewItems:  []domain.ProjectVersionReviewItem{},
		CreatedBy:    currentUsername(ctx),
		CreatedAt:    now,
	}
	// A version with nothing to compare needs no model, so it never waits for one.
	switch {
	case baseline == nil:
		created.ReviewStatus, created.Summary, created.ReviewedAt = domain.ProjectVersionReviewSkipped,
			"首个版本只记录各仓库的基线，没有可对比的上一版本。", &now
	case !versionHasChanges(created):
		created.ReviewStatus, created.Summary, created.ReviewedAt = domain.ProjectVersionReviewSkipped,
			"各仓库在本版本与上一版本之间没有代码变更，知识库与角色记忆无需复核。", &now
	}
	if err := s.store.CreateProjectVersion(ctx, created); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "版本 "+version+" 已存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法创建版本")
		return
	}
	if created.ReviewStatus == domain.ProjectVersionReviewPending {
		go s.runProjectVersionReview(context.WithoutCancel(ctx), projectID, created.ID)
	}
	writeJSON(w, http.StatusCreated, created)
}

// resolveProjectVersionRefs settles where every repository stands in the new version. A repository
// the request names is synchronized and its ref resolved to a commit; one it leaves out keeps the ref
// and the commit of the previous version. The baseline of each is the commit the previous version had.
func (s *Server) resolveProjectVersionRefs(ctx context.Context, prj *domain.Project, picked []projectVersionRepoPick, baseline *domain.ProjectVersion) ([]domain.ProjectVersionRepo, error) {
	repos, err := s.store.ListProjectRepos(ctx, prj.ID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*domain.ProjectRepo, len(repos))
	for _, r := range repos {
		byID[r.ID] = r
	}

	refs := make([]domain.ProjectVersionRepo, 0, len(picked))
	seen := make(map[string]bool, len(picked))
	// The mirrors are fetched in turn under one process-wide lock, so all of them share one budget.
	syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for _, pick := range picked {
		r, ok := byID[pick.RepoID]
		if !ok {
			return nil, fmt.Errorf("%w：%s", errVersionRepoNotFound, pick.RepoID)
		}
		// A repository named twice keeps its first ref.
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		ref := strings.TrimSpace(pick.Ref)
		if ref == "" {
			return nil, fmt.Errorf("%w：仓库「%s」", errVersionRefBlank, r.Name)
		}
		s.syncConfiguredRepo(syncCtx, prj.Key, prj.ID, r.ID)
		commit, err := s.repos.ResolveRef(syncCtx, prj.Key, r.Name, ref)
		if err != nil {
			return nil, fmt.Errorf("%w：仓库「%s」中没有「%s」，请确认分支、标签或提交号已推送到远端", errVersionRefNotFound, r.Name, ref)
		}
		out := domain.ProjectVersionRepo{RepoID: r.ID, RepoName: r.Name, Ref: ref, Commit: commit}
		if baseline != nil {
			for _, prev := range baseline.RepoRefs {
				// A repository deleted and added back under the same name continues from that name.
				if prev.RepoID == r.ID || prev.RepoName == r.Name {
					out.FromCommit = prev.Commit
					break
				}
			}
		}
		if out.FromCommit != "" && out.FromCommit != commit {
			if count, err := s.repos.CountCommits(syncCtx, prj.Key, r.Name, out.FromCommit, commit); err == nil {
				out.CommitCount = count
			} else {
				s.logger.Warn("count version commits failed", "project_id", prj.ID, "repo", r.Name, "error", err)
			}
		}
		refs = append(refs, out)
	}
	if baseline != nil {
		for _, prev := range baseline.RepoRefs {
			if seen[prev.RepoID] {
				continue
			}
			if r, ok := byID[prev.RepoID]; ok {
				seen[r.ID] = true
				refs = append(refs, domain.ProjectVersionRepo{
					RepoID: r.ID, RepoName: r.Name, Ref: prev.Ref, Commit: prev.Commit, FromCommit: prev.Commit,
				})
			}
		}
	}
	slices.SortFunc(refs, func(a, b domain.ProjectVersionRepo) int { return strings.Compare(a.RepoName, b.RepoName) })
	return refs, nil
}

// versionHasChanges reports whether any repository moved between the previous and this version.
func versionHasChanges(v *domain.ProjectVersion) bool {
	for _, ref := range v.RepoRefs {
		if ref.FromCommit != "" && ref.FromCommit != ref.Commit && ref.CommitCount > 0 {
			return true
		}
	}
	return false
}

// currentUsername is the signed-in user's name, or empty outside a request that carries one.
func currentUsername(ctx context.Context) string {
	if u := auth.CurrentUser(ctx); u != nil {
		return u.Username
	}
	return ""
}

// handleReviewProjectVersion starts the review of a version again, for one that failed or whose
// result is worth a second pass.
func (s *Server) handleReviewProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID, versionID := chi.URLParam(r, "id"), chi.URLParam(r, "version_id")
	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "版本不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取版本")
		return
	}
	if v.ReviewStatus.InFlight() {
		writeErr(w, http.StatusConflict, "该版本的分析正在进行")
		return
	}
	v.ReviewStatus, v.ReviewError, v.ReviewRunID, v.Summary, v.ReviewedAt = domain.ProjectVersionReviewPending, "", "", "", nil
	v.ReviewItems = []domain.ProjectVersionReviewItem{}
	if err := s.store.UpdateProjectVersionReview(ctx, v); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法更新版本")
		return
	}
	go s.runProjectVersionReview(context.WithoutCancel(ctx), projectID, v.ID)
	writeJSON(w, http.StatusAccepted, v)
}

// handleDeleteProjectVersion removes a version record. Only the newest one goes, so a mistyped
// version number can be corrected; what its review wrote to the knowledge base or the memory stays.
func (s *Server) handleDeleteProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID, versionID := chi.URLParam(r, "id"), chi.URLParam(r, "version_id")
	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "版本不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取版本")
		return
	}
	versions, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取版本列表")
		return
	}
	if len(versions) == 0 || versions[0].ID != v.ID {
		writeErr(w, http.StatusConflict, "只能删除最新的一条版本记录")
		return
	}
	if v.ReviewStatus.InFlight() {
		writeErr(w, http.StatusConflict, "该版本的分析正在进行，结束后才能删除")
		return
	}
	if err := s.store.DeleteProjectVersion(ctx, projectID, v.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法删除版本")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// runProjectVersionReview reviews one version. The reviews of a project run one at a time: a second
// waits for the first, and gives up when it finds its version no longer waiting for it.
func (s *Server) runProjectVersionReview(ctx context.Context, projectID, versionID string) {
	mu := s.versionReviewLock(projectID)
	mu.Lock()
	defer mu.Unlock()

	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil || v.ReviewStatus != domain.ProjectVersionReviewPending {
		return
	}
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		s.finishProjectVersionReview(ctx, v, errors.New("项目已不存在，无法分析"))
		return
	}
	v.ReviewStatus, v.ReviewError = domain.ProjectVersionReviewRunning, ""
	if err := s.saveProjectVersionReview(ctx, v); err != nil {
		s.logger.Warn("mark version review running failed", "version_id", v.ID, "error", err)
		return
	}
	s.reviewProjectVersion(ctx, prj, v)
}

// versionReviewLock is the lock that keeps the version reviews of one project one at a time.
func (s *Server) versionReviewLock(projectID string) *sync.Mutex {
	held, _ := s.versionReviewMus.LoadOrStore(projectID, &sync.Mutex{})
	return held.(*sync.Mutex)
}

func (s *Server) reviewProjectVersion(ctx context.Context, prj *domain.Project, v *domain.ProjectVersion) {
	changes := s.versionRepoChanges(ctx, prj, v)
	if len(changes) == 0 {
		now := time.Now().UTC()
		v.ReviewStatus, v.Summary, v.ReviewedAt = domain.ProjectVersionReviewCompleted,
			"本版本与上一版本之间没有可比较的代码变更，知识库与角色记忆无需复核。", &now
		s.finishProjectVersionReview(ctx, v, nil)
		return
	}

	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	harnessCfg := s.cfg.Harness
	s.cfgMu.RUnlock()
	llmCfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, prj.AgentConfig.Models, llmCfg)
	if err != nil || !llm.HasChatModel(llmCfg, resolved.Profile, string(domain.AgentRoleCurator), "") {
		s.finishProjectVersionReview(ctx, v, errors.New("未配置总结 Agent（curator）可用的模型档位或 provider 密钥，配置后可重新分析"))
		return
	}

	var onEvent func(*domain.AgentEvent)
	if s.sse != nil {
		onEvent = s.sse.Publish
	}
	runCtx, cancel := context.WithTimeout(ctx, versionReviewTimeout)
	defer cancel()
	res, reviewErr := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg)).ReviewVersion(runCtx, curator.VersionReviewRequest{
		Project:          prj,
		Version:          v.Version,
		PreviousVersion:  s.previousProjectVersion(ctx, prj.ID, v.ID),
		ProfileName:      resolved.ProfileName,
		ModelName:        resolved.Profile.Model,
		MaxContextTokens: resolved.Profile.MaxContext,
		KeepRecentTokens: harnessCfg.CompactionKeepRecentTokens,
		TriggerRatio:     harnessCfg.CompactionTriggerRatio,
		Repos:            s.repos,
		RepoChanges:      changes,
		OnEvent:          onEvent,
	})
	updatedDocs, updatedMemory := 0, 0
	if res != nil {
		updatedDocs, updatedMemory = len(res.UpdatedDocs), len(res.UpdatedMemory)
		v.ReviewRunID, v.Summary, v.ReviewItems = res.RunID, res.Summary, res.Items
	}
	s.finishProjectVersionReview(ctx, v, reviewErr)
	s.logger.Info("version review finished", "project_id", prj.ID, "version_id", v.ID,
		"run_id", v.ReviewRunID, "status", v.ReviewStatus, "updated_docs", updatedDocs, "updated_memory", updatedMemory)
}

// finishProjectVersionReview records how a review ended. A reviewErr marks it failed but keeps what
// it wrote and said before failing.
func (s *Server) finishProjectVersionReview(ctx context.Context, v *domain.ProjectVersion, reviewErr error) {
	now := time.Now().UTC()
	v.ReviewedAt = &now
	if reviewErr != nil {
		v.ReviewStatus = domain.ProjectVersionReviewFailed
		v.ReviewError = clipRunes(reviewErr.Error(), 500)
	} else {
		v.ReviewStatus = domain.ProjectVersionReviewCompleted
		v.ReviewError = ""
	}
	if err := s.saveProjectVersionReview(ctx, v); err != nil {
		s.logger.Warn("save version review failed", "version_id", v.ID, "error", err)
	}
}

func (s *Server) saveProjectVersionReview(ctx context.Context, v *domain.ProjectVersion) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.store.UpdateProjectVersionReview(saveCtx, v)
}

// versionRepoChanges gathers, for every repository that moved in this version, the commits and the
// diffstat between the previous commit and this one. A repository that cannot be read is left out.
func (s *Server) versionRepoChanges(ctx context.Context, prj *domain.Project, v *domain.ProjectVersion) []curator.VersionRepoChange {
	var changes []curator.VersionRepoChange
	for _, ref := range v.RepoRefs {
		if ref.FromCommit == "" || ref.FromCommit == ref.Commit {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		commits, truncated, err := s.repos.RangeCommits(readCtx, prj.Key, ref.RepoName, ref.FromCommit, ref.Commit, 0, versionPromptCommits)
		if err != nil {
			cancel()
			s.logger.Warn("read version commits failed", "project_id", prj.ID, "repo", ref.RepoName, "error", err)
			continue
		}
		stat, statErr := s.repos.DiffStat(readCtx, prj.Key, ref.RepoName, ref.FromCommit, ref.Commit, 12*1024)
		cancel()
		if statErr != nil {
			stat = ""
		}
		changes = append(changes, curator.VersionRepoChange{
			RepoName: ref.RepoName, Ref: ref.Ref, FromCommit: ref.FromCommit, ToCommit: ref.Commit,
			CommitCount: ref.CommitCount, Commits: commits, Truncated: truncated, DiffStat: stat,
		})
	}
	return changes
}

// previousProjectVersion is the version number of the record right before one version.
func (s *Server) previousProjectVersion(ctx context.Context, projectID, versionID string) string {
	versions, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		return ""
	}
	for i, item := range versions {
		if item.ID == versionID && i+1 < len(versions) {
			return versions[i+1].Version
		}
	}
	return ""
}
